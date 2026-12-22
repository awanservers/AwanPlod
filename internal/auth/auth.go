// Package auth berisi primitif keamanan AwanPlod: hashing kata sandi
// argon2id, token sesi, token CSRF, dan rate limit login.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Parameter argon2id. Memori 64 MiB, 3 iterasi, paralelisme 2.
const (
	argonMemoryKiB  = 64 * 1024
	argonIterations = 3
	argonParallel   = 2
	argonSaltLen    = 16
	argonKeyLen     = 32
)

// HashPassword membuat hash argon2id dalam format PHC:
// $argon2id$v=19$m=65536,t=3,p=2$<salt b64>$<hash b64>
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("membuat salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonIterations, argonMemoryKiB, argonParallel, argonKeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemoryKiB, argonIterations, argonParallel,
		enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// VerifyPassword memeriksa kata sandi terhadap hash format PHC argon2id.
// Hash yang rusak/tidak dikenal selalu menghasilkan false.
func VerifyPassword(encodedHash, password string) bool {
	parts := strings.Split(encodedHash, "$")
	// ["", "argon2id", "v=19", "m=...,t=...,p=...", salt, hash]
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var memory uint32
	var iterations uint32
	var parallel uint8
	for _, kv := range strings.Split(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return false
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return false
		}
		switch k {
		case "m":
			memory = uint32(n)
		case "t":
			iterations = uint32(n)
		case "p":
			if n < 1 || n > 255 {
				return false
			}
			parallel = uint8(n)
		default:
			return false
		}
	}
	// Tolak parameter tidak masuk akal agar hash rusak tidak membuat
	// proses kehabisan memori/CPU.
	if memory < 8*1024 || memory > 1024*1024 || iterations < 1 || iterations > 10 || parallel < 1 {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := enc.DecodeString(parts[5])
	if err != nil || len(want) == 0 || len(want) > 64 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, iterations, memory, parallel, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// NewToken membuat token acak 32 byte ter-encode base64url, untuk cookie sesi
// dan cookie CSRF.
func NewToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("membuat token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashToken mengembalikan hash SHA-256 hex dari token sesi. Hanya hash ini
// yang disimpan di database, jadi bocornya database tidak membocorkan sesi.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CSRFToken menurunkan nilai field form CSRF dari token cookie CSRF memakai
// HMAC-SHA256 dengan secret aplikasi. Penyerang yang bisa menanam cookie
// (mis. dari subdomain) tetap tidak bisa membuat nilai form yang cocok
// tanpa mengetahui secret.
func CSRFToken(secret []byte, cookieToken string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("awanplod-csrf:"))
	mac.Write([]byte(cookieToken))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ValidCSRF memeriksa nilai field form CSRF terhadap token cookie.
func ValidCSRF(secret []byte, cookieToken, formToken string) bool {
	if cookieToken == "" || formToken == "" {
		return false
	}
	want := CSRFToken(secret, cookieToken)
	return subtle.ConstantTimeCompare([]byte(want), []byte(formToken)) == 1
}

// ErrRateLimited dikembalikan bila percobaan login melebihi batas.
var ErrRateLimited = errors.New("terlalu banyak percobaan login")

// Batas pertumbuhan map limiter: kunci panjang di-hash, jumlah entri
// dibatasi, dan entri kedaluwarsa disapu berkala. Tanpa ini penyerang bisa
// membuat map tumbuh tanpa batas dengan nama pengguna/IP berbeda-beda.
const (
	// maxLimiterKeyLen adalah panjang kunci maksimum yang disimpan apa
	// adanya; kunci lebih panjang diganti hash SHA-256 hex (64 karakter).
	maxLimiterKeyLen = 128
	// maxLimiterEntries adalah jumlah entri maksimum dalam map limiter.
	maxLimiterEntries = 10000
	// limiterSweepInterval adalah jeda minimum antar sapuan entri
	// kedaluwarsa saat Reserve dipanggil (di luar sapuan paksa saat penuh).
	limiterSweepInterval = time.Minute
)

type loginAttempt struct {
	failures  int
	inFlight  int
	windowEnd time.Time
}

// LoginLimiter membatasi percobaan login per kunci (IP + nama pengguna)
// dalam jendela waktu tetap. Aman dipakai bersamaan.
//
// Percobaan harus direservasi secara atomik lewat Reserve SEBELUM verifikasi
// kata sandi (argon2id lambat): percobaan yang sedang berjalan ikut dihitung,
// jadi N permintaan paralel tidak bisa semuanya lolos pemeriksaan lalu baru
// dicatat gagal sesudahnya. Setiap Reserve yang berhasil wajib ditutup tepat
// satu kali dengan ReleaseFailure, ReleaseSuccess, atau Release.
type LoginLimiter struct {
	mu          sync.Mutex
	maxFailures int
	window      time.Duration
	now         func() time.Time
	attempts    map[string]*loginAttempt
	lastSweep   time.Time
}

// NewLoginLimiter membuat limiter: maksimal maxFailures kegagalan per window.
func NewLoginLimiter(maxFailures int, window time.Duration) *LoginLimiter {
	return &LoginLimiter{
		maxFailures: maxFailures,
		window:      window,
		now:         time.Now,
		attempts:    make(map[string]*loginAttempt),
	}
}

// normalizeKey membatasi panjang kunci yang disimpan: kunci sangat panjang
// (mis. nama pengguna 64 KiB dari form) diganti hash-nya agar map tidak
// menyimpan string raksasa per entri. Kunci berbeda tetap berbeda.
func normalizeKey(key string) string {
	if len(key) <= maxLimiterKeyLen {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// sweepLocked menghapus entri kedaluwarsa yang tidak punya percobaan berjalan.
// Pemanggil harus memegang l.mu.
func (l *LoginLimiter) sweepLocked(now time.Time) {
	for key, a := range l.attempts {
		if a.inFlight == 0 && !now.Before(a.windowEnd) {
			delete(l.attempts, key)
		}
	}
	l.lastSweep = now
}

// makeRoomLocked memastikan ada ruang untuk entri baru: sapu entri
// kedaluwarsa dulu, lalu eviksi entri tanpa percobaan berjalan dan belum
// terkunci penuh yang jendelanya paling dulu berakhir. Mengembalikan false
// bila map penuh oleh entri yang semuanya sedang berjalan/terkunci
// (permintaan ditolak, bukan map dibiarkan tumbuh). Pemanggil harus
// memegang l.mu.
func (l *LoginLimiter) makeRoomLocked(now time.Time) bool {
	if len(l.attempts) < maxLimiterEntries {
		return true
	}
	l.sweepLocked(now)
	for len(l.attempts) >= maxLimiterEntries {
		oldestKey := ""
		var oldestEnd time.Time
		for key, a := range l.attempts {
			if a.inFlight > 0 {
				continue // jangan eviksi reservasi yang sedang berjalan
			}
			if a.failures >= l.maxFailures {
				continue // jangan eviksi kunci yang sedang terkunci penuh:
				// banjir kunci lain tidak boleh menghapus lockout korban
			}
			if oldestKey == "" || a.windowEnd.Before(oldestEnd) {
				oldestKey, oldestEnd = key, a.windowEnd
			}
		}
		if oldestKey == "" {
			return false
		}
		delete(l.attempts, oldestKey)
	}
	return true
}

// Reserve memesan satu slot percobaan untuk kunci ini secara atomik.
// Mengembalikan false bila kegagalan tercatat + percobaan yang sedang
// berjalan sudah mencapai batas (pemanggil menjawab 429 tanpa memverifikasi
// kata sandi). Reserve yang berhasil wajib ditutup tepat satu kali.
func (l *LoginLimiter) Reserve(key string) bool {
	key = normalizeKey(key)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastSweep) >= limiterSweepInterval {
		l.sweepLocked(now)
	}
	a, ok := l.attempts[key]
	if ok && !now.Before(a.windowEnd) {
		// Jendela lewat: kegagalan lama hangus. Percobaan yang masih
		// berjalan tetap menempati slot agar tidak bisa dilewati paralel.
		a.failures = 0
		a.windowEnd = now.Add(l.window)
	}
	if ok {
		if a.failures+a.inFlight >= l.maxFailures {
			return false
		}
		a.inFlight++
		return true
	}
	if !l.makeRoomLocked(now) {
		return false
	}
	l.attempts[key] = &loginAttempt{inFlight: 1, windowEnd: now.Add(l.window)}
	return true
}

// releaseLocked menutup satu reservasi. Pemanggil harus memegang l.mu.
func (l *LoginLimiter) releaseLocked(key string) *loginAttempt {
	a, ok := l.attempts[normalizeKey(key)]
	if !ok {
		return nil
	}
	if a.inFlight > 0 {
		a.inFlight--
	}
	return a
}

// ReleaseFailure menutup reservasi sebagai kegagalan: slot berjalan dilepas
// dan kegagalan dicatat dalam jendela yang sama.
func (l *LoginLimiter) ReleaseFailure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.releaseLocked(key); a != nil {
		a.failures++
	}
}

// ReleaseSuccess menutup reservasi sebagai keberhasilan: kegagalan tercatat
// dihapus agar pengguna sah tidak terkunci, dan entri dibuang bila tidak ada
// percobaan lain yang sedang berjalan untuk kunci yang sama.
func (l *LoginLimiter) ReleaseSuccess(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.releaseLocked(key); a != nil {
		a.failures = 0
		if a.inFlight == 0 {
			delete(l.attempts, normalizeKey(key))
		}
	}
}

// Release menutup reservasi tanpa mencatat kegagalan maupun keberhasilan,
// untuk kegagalan di luar kredensial (mis. database error) agar pengguna sah
// tidak terkunci oleh gangguan server.
func (l *LoginLimiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.releaseLocked(key); a != nil && a.inFlight == 0 && a.failures == 0 {
		delete(l.attempts, normalizeKey(key))
	}
}
