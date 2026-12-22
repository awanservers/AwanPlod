package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/awanservers/AwanPlod/internal/store"
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,32}$`)

const minPasswordLen = 10

// noStore melarang cache menyimpan halaman auth (form login/setup dan
// responsnya) di browser/proxy bersama.
func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// loginKey membuat kunci rate limit IP + nama pengguna. Nama pengguna sah
// maks 32 karakter; yang lebih panjang diganti hash-nya agar kunci map
// limiter tidak menyimpan string raksasa dari form.
func (s *Server) loginKey(r *http.Request, username string) string {
	name := strings.ToLower(username)
	if len(name) > 64 {
		sum := sha256.Sum256([]byte(name))
		name = "sha256:" + hex.EncodeToString(sum[:])
	}
	return s.clientIP(r) + "|" + name
}

// sanitizeLogText mengganti newline dan karakter kontrol lain
// dengan spasi agar teks dari input pengguna tidak memecah log
// aktivitas menjadi beberapa baris.
func sanitizeLogText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// handleSetupForm menampilkan form pembuatan admin pertama. Hanya tersedia
// selama belum ada pengguna sama sekali.
func (s *Server) handleSetupForm(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if n > 0 {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "setup.html", pageData{Title: "Buat Admin Pertama"})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	// PostFormValue: kredensial hanya dari body form, tidak pernah dari
	// query string (query bisa bocor ke log/riwayat).
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")

	// Rate limit setup per IP: reservasi atomik sebelum kerja mahal apa pun.
	key := "setup|" + s.clientIP(r)
	if !s.setupLimiter.Reserve(key) {
		http.Error(w, "Terlalu banyak percobaan setup. Coba lagi dalam 15 menit.", http.StatusTooManyRequests)
		return
	}
	// Serialkan setup: hanya satu permintaan yang boleh lanjut (dan
	// menjalankan hashing argon2id) pada satu waktu.
	if !s.setupMu.TryLock() {
		s.setupLimiter.Release(key)
		http.Error(w, "Setup sedang diproses. Coba lagi sebentar.", http.StatusTooManyRequests)
		return
	}
	defer s.setupMu.Unlock()

	fail := func(status int, msg string) {
		s.setupLimiter.ReleaseFailure(key)
		s.render(w, r, status, "setup.html", pageData{
			Title: "Buat Admin Pertama", Error: msg, Username: username,
		})
	}

	// Setup harus masih terbuka SEBELUM validasi/hash: sesudah admin ada,
	// endpoint ini menolak murah tanpa menjalankan argon2id.
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.setupLimiter.Release(key)
		s.serverError(w, r, err)
		return
	}
	if n > 0 {
		s.setupLimiter.ReleaseFailure(key)
		http.Error(w, "Admin pertama sudah dibuat. Silakan masuk.", http.StatusForbidden)
		return
	}

	if !usernamePattern.MatchString(username) {
		fail(http.StatusBadRequest, "Nama pengguna harus 3–32 karakter: huruf, angka, titik, strip, atau garis bawah.")
		return
	}
	if len(password) < minPasswordLen {
		fail(http.StatusBadRequest, "Kata sandi minimal 10 karakter.")
		return
	}
	if password != confirm {
		fail(http.StatusBadRequest, "Konfirmasi kata sandi tidak sama.")
		return
	}

	hash, err := s.hashPassword(password)
	if err != nil {
		s.setupLimiter.Release(key)
		s.serverError(w, r, err)
		return
	}
	user, err := s.store.CreateFirstAdmin(r.Context(), username, hash)
	if errors.Is(err, store.ErrAlreadySetup) {
		s.setupLimiter.ReleaseFailure(key)
		http.Error(w, "Admin pertama sudah dibuat. Silakan masuk.", http.StatusForbidden)
		return
	}
	if err != nil {
		s.setupLimiter.Release(key)
		s.serverError(w, r, err)
		return
	}
	s.setupLimiter.ReleaseSuccess(key)
	s.logActivity(r.Context(), user.ID, &user, "setup",
		"Akun admin pertama dibuat.", 0, 0)
	if err := s.startSession(w, r, user); err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if s.currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if n, err := s.store.CountUsers(r.Context()); err == nil && n == 0 {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	s.render(w, r, http.StatusOK, "login.html", pageData{Title: "Masuk"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	// PostFormValue: kredensial hanya dari body form, tidak pernah dari
	// query string (query bisa bocor ke log/riwayat).
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	key := s.loginKey(r, username)

	// Reservasi atomik SEBELUM verifikasi argon2id: percobaan paralel
	// ikut dihitung, jadi batas tidak bisa dilewati dengan menembak
	// banyak permintaan sekaligus.
	if !s.limiter.Reserve(key) {
		s.render(w, r, http.StatusTooManyRequests, "login.html", pageData{
			Title:    "Masuk",
			Error:    "Terlalu banyak percobaan masuk yang gagal. Coba lagi dalam 15 menit.",
			Username: username,
		})
		return
	}

	user, err := s.authenticate(r.Context(), username, password)
	if errors.Is(err, errInvalidCredentials) || errors.Is(err, errAccountInactive) {
		s.limiter.ReleaseFailure(key)
		// Log gagal secukupnya, tanpa kata sandi. Nama yang dicoba
		// disanitasi dari newline/karakter kontrol (log tetap satu
		// baris, tidak bisa menyuntikkan baris log palsu) dan
		// dibatasi panjangnya; subjek hanya bila akunnya ada.
		attempted := sanitizeLogText(username)
		if len(attempted) > 64 {
			attempted = attempted[:64]
		}
		msg := "Percobaan masuk gagal untuk nama pengguna " + attempted + "."
		errText := "Nama pengguna atau kata sandi salah."
		if errors.Is(err, errAccountInactive) {
			msg = "Percobaan masuk ditolak: akun " + attempted + " sedang dinonaktifkan."
			errText = "Akun ini sedang dinonaktifkan admin. Hubungi admin untuk mengaktifkannya lagi."
		}
		var actor *store.User
		if user.ID > 0 {
			actor = &user
		}
		s.logActivity(r.Context(), user.ID, actor, "login_gagal", msg, 0, 0)
		s.render(w, r, http.StatusUnauthorized, "login.html", pageData{
			Title:    "Masuk",
			Error:    errText,
			Username: username,
		})
		return
	}
	if err != nil {
		// Gangguan server bukan kegagalan kredensial: jangan kunci user.
		s.limiter.Release(key)
		s.serverError(w, r, err)
		return
	}

	s.limiter.ReleaseSuccess(key)
	s.logActivity(r.Context(), user.ID, &user, "login",
		"Berhasil masuk ke panel.", 0, 0)
	if err := s.startSession(w, r, user); err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	http.Error(w, "Terjadi kesalahan di server. Coba lagi nanti.", http.StatusInternalServerError)
}
