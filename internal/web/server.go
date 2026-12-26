// Package web adalah lapisan HTTP AwanPlod: routing, middleware sesi/CSRF,
// dan halaman server-rendered (html/template embed).
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zona IANA browser di binary Alpine tanpa tzdata sistem

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/googleauth"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static/style.css
var styleCSS []byte

//go:embed static/app.js
var appJS []byte

// staticVersion adalah sidik jari isi aset statis (12 hex pertama
// SHA-256 gabungan style.css + app.js), ditempel sebagai ?v=... di URL
// aset pada layout. Isi aset berubah → URL berubah, jadi browser tidak
// memakai CSS/JS lama dari cache sesudah upgrade; karena itu aset boleh
// di-cache lama + immutable.
var staticVersion = func() string {
	h := sha256.New()
	h.Write(styleCSS)
	h.Write(appJS)
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

const (
	sessionCookie = "awanplod_session"
	csrfCookie    = "awanplod_csrf"
	sessionTTL    = 7 * 24 * time.Hour

	// maxFormBodyBytes membatasi body form panel. Form tugas nanti memuat
	// deskripsi s.d. 5000 byte, jadi 64 KiB jauh di atas kebutuhan sah
	// sekaligus menolak body raksasa sebelum diparse.
	maxFormBodyBytes = 64 << 10

	// credentialsJSONPath adalah satu-satunya form multipart panel:
	// upload file client_secret JSON Google di Pengaturan.
	credentialsJSONPath = "/pengaturan/kredensial-json"
	// maxCredentialsJSONBodyBytes membatasi body upload JSON itu.
	// Lebih besar dari batas file-nya (64 KiB, ditegakkan handler
	// dengan pesan bahasa manusia) agar file kebesaran yang wajar
	// tetap sampai ke handler, bukan ditolak 413 polos middleware.
	maxCredentialsJSONBodyBytes = 1 << 20
)

// Options adalah opsi Server di luar dependensi wajib.
type Options struct {
	// TrustProxy mempercayai X-Forwarded-For (IP klien untuk rate limit)
	// dan X-Forwarded-Proto (cookie Secure + skema Redirect URI OAuth).
	// Hanya aktifkan bila aplikasi hanya bisa diakses lewat reverse
	// proxy tepercaya; lihat config.
	TrustProxy bool
	// PublicOrigin memin origin publik (mis.
	// "https://awanplod.awanservers.com") untuk Redirect URI OAuth;
	// kosong berarti origin diturunkan dari Host request. Nilai ini
	// sudah divalidasi config; di produksi isi agar Host asing tidak
	// bisa menggeser Redirect URI.
	PublicOrigin string
	// Google adalah klien Google API; nil berarti URL bawaan Google.
	// Tes menginjeksi klien dengan URL server httptest.
	Google *googleapi.Client
	// Now adalah sumber waktu untuk kedaluwarsa state OAuth; nil berarti
	// time.Now. Tes menginjeksi jam palsu.
	Now func() time.Time
}

// Server memegang dependensi handler HTTP.
type Server struct {
	store  *store.Store
	secret []byte
	box    *secretbox.Box
	google *googleapi.Client
	// tokens adalah jalur refresh token bersama worker unggahan.
	tokens       *googleauth.Refresher
	now          func() time.Time
	trustProxy   bool
	publicOrigin string
	limiter      *auth.LoginLimiter
	setupLimiter *auth.LoginLimiter
	// setupMu menserialkan pembuatan admin pertama agar permintaan setup
	// paralel tidak sama-sama menjalankan hashing argon2id.
	setupMu sync.Mutex
	// reportCache menyimpan hasil menu Laporan per channel+rentang
	// (TTL di report.go) agar tidak boros kuota API.
	reportMu         sync.Mutex
	reportCache      map[string]reportBundle
	reportRefreshing map[string]bool
	reachSyncing     map[int64]bool
	// hashPassword bisa diganti tes untuk membuktikan setup tertutup
	// tidak menjalankan hashing.
	hashPassword func(string) (string, error)
	tmpl         *template.Template
	handler      http.Handler
}

// New membuat Server dengan routing lengkap.
func New(st *store.Store, secret []byte, opts Options) (*Server, error) {
	tmpl, err := template.New("").Funcs(template.FuncMap{
		// add untuk nomor urut daftar: Start halaman + indeks baris.
		"add": func(a, b int) int { return a + b },
	}).ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("memuat template: %w", err)
	}
	box := secretbox.New(secret)
	s := &Server{
		store:        st,
		secret:       secret,
		box:          box,
		google:       opts.Google,
		tokens:       &googleauth.Refresher{Store: st, Box: box, Google: opts.Google},
		now:          opts.Now,
		trustProxy:   opts.TrustProxy,
		publicOrigin: opts.PublicOrigin,
		limiter:      auth.NewLoginLimiter(5, 15*time.Minute),
		setupLimiter: auth.NewLoginLimiter(10, 15*time.Minute),
		hashPassword: auth.HashPassword,
		tmpl:         tmpl,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /static/style.css", s.handleStyle)
	mux.HandleFunc("GET /static/app.js", s.handleAppJS)
	mux.HandleFunc("GET /about", s.handlePublic("about.html", "Tentang AwanPlod"))
	mux.HandleFunc("GET /privacy", s.handlePublic("privacy.html", "Kebijakan Privasi"))
	mux.HandleFunc("GET /terms", s.handlePublic("terms.html", "Syarat Layanan"))
	mux.HandleFunc("GET /setup", s.handleSetupForm)
	mux.HandleFunc("POST /setup", s.handleSetup)
	mux.HandleFunc("GET /login", s.handleLoginForm)
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", s.requireAuth(s.handleLogout))
	mux.HandleFunc("GET /{$}", s.requireAuth(s.handleHome))
	// Tugas: admin semua; pengguna hanya history akunnya (pemilik
	// channel). Channel/log juga untuk pengguna (miliknya sendiri).
	mux.HandleFunc("GET /channel", s.requireAuth(s.handleChannels))
	mux.HandleFunc("POST /channel/tautkan", s.requireAuth(s.handleStartOAuth))
	mux.HandleFunc("POST /channel/{id}/cek", s.requireAuth(s.handleCheckChannel))
	mux.HandleFunc("GET /oauth/callback", s.requireAuth(s.handleOAuthCallback))
	mux.HandleFunc("GET /log", s.requireAuth(s.handleActivityLog))
	mux.HandleFunc("GET /laporan", s.requireAuth(s.handleReport))
	mux.HandleFunc("GET /tugas/baru", s.requireAuth(s.handleNewTaskForm))
	mux.HandleFunc("POST /tugas", s.requireAuth(s.handleCreateTask))
	mux.HandleFunc("GET /tugas/{id}", s.requireAuth(s.handleTaskDetail))
	mux.HandleFunc("POST /tugas/{id}/batal", s.requireAuth(s.handleCancelTask))
	mux.HandleFunc("POST /tugas/{id}/ulangi", s.requireAuth(s.handleRetryTask))
	mux.HandleFunc("POST /tugas/{id}/jadwal", s.requireAuth(s.handleEditTaskSchedule))
	mux.HandleFunc("GET /api/tugas", s.requireAuth(s.handleTasksJSON))
	mux.HandleFunc("GET /api/channel/{id}/playlists", s.requireAuth(s.handleChannelPlaylists))
	// Pengaturan kredensial, menu Pengguna, putus channel: admin saja.
	admin := func(next func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
		return s.requireRole(store.RoleAdmin, next)
	}
	mux.HandleFunc("GET /pengaturan", admin(s.handleSettings))
	mux.HandleFunc("POST /pengaturan/kredensial", admin(s.handleSaveCredentials))
	mux.HandleFunc("POST "+credentialsJSONPath, admin(s.handleUploadCredentialsJSON))
	mux.HandleFunc("POST /pengaturan/sandi", admin(s.handleChangeOwnPassword))
	mux.HandleFunc("POST /channel/{id}/putus", admin(s.handleDisconnectChannel))
	mux.HandleFunc("GET /pengguna", admin(s.handleUsers))
	mux.HandleFunc("POST /pengguna", admin(s.handleCreateAccount))
	mux.HandleFunc("POST /pengguna/{id}/sandi", admin(s.handleResetAccountPassword))
	mux.HandleFunc("POST /pengguna/{id}/nonaktif", admin(s.handleSetAccountActive(false)))
	mux.HandleFunc("POST /pengguna/{id}/aktif", admin(s.handleSetAccountActive(true)))
	mux.HandleFunc("POST /pengguna/{id}/hapus", admin(s.handleDeleteAccount))
	mux.HandleFunc("POST /pengguna/{id}/putus-channel", admin(s.handleDisconnectAccountChannel))
	// Catch-all: halaman tak dikenal dijawab halaman 404 Bahasa
	// Indonesia yang rapi, bukan teks polos bawaan Go. Pola yang lebih
	// spesifik di atas tetap menang.
	mux.HandleFunc("/", s.handleNotFound)

	s.handler = s.securityHeaders(s.limitBody(s.csrfProtect(mux)))
	return s, nil
}

// Handler mengembalikan http.Handler siap pakai.
func (s *Server) Handler() http.Handler { return s.handler }

// HTTPServer membuat http.Server dengan timeout yang wajar untuk panel.
// Worker streaming Drive→YouTube berjalan di latar, bukan handler HTTP,
// jadi timeout ini tidak membunuh transfer file yang lama; handler panel
// sendiri hanya form kecil dan polling JSON.
func (s *Server) HTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// userView adalah tampilan pengguna untuk template: sengaja tanpa
// PasswordHash agar hash tidak pernah ikut terbawa ke lapisan tampilan.
type userView struct {
	Username string
	Role     string
}

func viewUser(user *store.User) *userView {
	if user == nil {
		return nil
	}
	role := user.Role
	if role == store.RoleOperator {
		role = "pengguna"
	}
	return &userView{Username: user.Username, Role: role}
}

// pageData adalah data bersama semua halaman. Sengaja tidak ada field
// untuk Client Secret / refresh token: nilai rahasia tidak pernah masuk
// lapisan tampilan.
type pageData struct {
	Title string
	User  *userView
	CSRF  string
	// StaticVersion adalah sidik jari aset statis untuk cache-busting
	// URL /static/...?v=... di layout; diisi render() selalu.
	StaticVersion string
	Error         string
	// Notice adalah pesan berhasil dari redirect (kode flash yang sudah
	// dipetakan ke teks tetap, bukan teks bebas dari URL).
	Notice string
	// Form diisi ulang sesudah validasi gagal (tanpa kata sandi).
	Username string

	// Halaman Pengaturan.
	CredentialsSet bool
	ClientID       string
	// OAuthError/OAuthWarning tampil di dalam tab Kredensial OAuth
	// (upload file JSON), bukan di atas tab, agar tidak tersembunyi
	// saat tab lain yang terbuka.
	OAuthError   string
	OAuthWarning string
	RedirectURI  string
	Users        []panelUserView
	// OperatorUsername diisi ulang sesudah buat-akun gagal validasi.
	OperatorUsername string

	// Halaman Channel: admin semua channel + pilihan akun tujuan
	// penautan; pengguna hanya channel miliknya (OwnChannel).
	Channels    []channelView
	OwnChannel  *channelView
	LinkTargets []panelUserView
	// PairTargets: akun aktif tanpa channel, tujuan memasangkan
	// channel yang belum terikat akun.
	PairTargets []panelUserView

	// Beranda admin: filter per akun/channel. Log: filter per akun.
	FilterUsers     []panelUserView
	FilterChannels  []channelView
	FilterUserID    int64
	FilterChannelID int64
	Activity        []activityView

	// Beranda, form tugas baru, detail tugas.
	Tasks       []taskView
	TasksPage   pageView
	ActivityPg  pageView
	UsersPage   pageView
	ChannelsPg  pageView
	AllUsers    []panelUserView // semua akun untuk tab Reset (daftar dipaginasi)
	Report      *reportView
	Task        *taskDetailView
	Form        *taskFormView
	FieldErrors map[string]string
}

// channelView adalah tampilan satu channel tertaut (tanpa token).
type channelView struct {
	ID            int64
	YouTubeID     string
	Title         string
	Handle        string // "@FiftyStatesOfRain"; kosong = belum diketahui
	PublicURL     string // link channel publik (handle, atau ID bila handle kosong)
	OwnerUserID   int64
	OwnerUsername string // kosong = belum terikat akun
	StatusLabel   string
	StatusClass   string
	LastChecked   string
	LastError     string
	// CanRelink: tombol Tautkan Ulang ditawarkan — status perlu
	// tautkan ulang/bermasalah, atau channel belum terikat akun
	// (admin memasangkannya ke akun tujuan pilihan).
	CanRelink bool
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, data pageData) {
	if data.CSRF == "" {
		data.CSRF = s.csrfFieldValue(w, r)
	}
	data.StaticVersion = staticVersion
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		log.Printf("render %s: %v", name, err)
	}
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// form-action mengizinkan accounts.google.com karena tombol
		// Tautkan adalah POST yang di-redirect ke halaman persetujuan
		// Google, dan browser memeriksa form-action sepanjang rantai
		// redirect form. Tujuan lain tetap tertutup.
		h.Set("Content-Security-Policy",
			"default-src 'self'; style-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'self'; form-action 'self' https://accounts.google.com")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		// Halaman auth dan halaman admin Google tidak boleh masuk cache,
		// termasuk respons penolakan middleware (403/413/415) sebelum
		// handler jalan. Callback OAuth membawa code sekali pakai di URL.
		switch {
		case r.URL.Path == "/" || r.URL.Path == "/login" || r.URL.Path == "/setup" ||
			strings.HasPrefix(r.URL.Path, "/pengaturan") || r.URL.Path == "/oauth/callback" ||
			r.URL.Path == "/pengguna" || r.URL.Path == "/log" ||
			strings.HasPrefix(r.URL.Path, "/channel") ||
			strings.HasPrefix(r.URL.Path, "/tugas") ||
			strings.HasPrefix(r.URL.Path, "/api/"):
			noStore(w)
		}
		next.ServeHTTP(w, r)
	})
}

// limitBody membatasi ukuran body request sebelum middleware/handler
// memarse apa pun, agar body raksasa tidak menghabiskan memori.
func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			limit := int64(maxFormBodyBytes)
			if r.URL.Path == credentialsJSONPath {
				limit = maxCredentialsJSONBodyBytes
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// isUnsafeMethod melaporkan method yang mengubah keadaan dan karena itu
// wajib token CSRF: semua selain GET/HEAD/OPTIONS (POST/PUT/PATCH/DELETE…).
func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// csrfProtect mewajibkan token CSRF valid pada semua method tidak aman.
// Form diparse di sini (body sudah dibatasi limitBody) agar token dibaca
// dari body form, bukan query string.
func (s *Server) csrfProtect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isUnsafeMethod(r.Method) {
			// Form panel biasa urlencoded; multipart hanya untuk
			// upload file JSON kredensial, ditolak di rute lain agar
			// ParseMultipartForm tidak menumpuk file temp di disk.
			if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
				if r.URL.Path != credentialsJSONPath {
					http.Error(w, "Format form tidak didukung.", http.StatusUnsupportedMediaType)
					return
				}
				// maxMemory >= batas body: seluruh multipart tinggal
				// di RAM, tidak ada file temp di disk. File JSON
				// tidak pernah disimpan; handler membacanya dari
				// memori lalu membuangnya.
				if err := r.ParseMultipartForm(maxCredentialsJSONBodyBytes); err != nil {
					var maxErr *http.MaxBytesError
					if errors.As(err, &maxErr) {
						http.Error(w, "Permintaan terlalu besar.", http.StatusRequestEntityTooLarge)
						return
					}
					http.Error(w, "Form tidak valid.", http.StatusBadRequest)
					return
				}
				if r.MultipartForm != nil {
					defer r.MultipartForm.RemoveAll()
				}
			} else if err := parseRequestForm(r); err != nil {
				var maxErr *http.MaxBytesError
				if errors.As(err, &maxErr) {
					http.Error(w, "Permintaan terlalu besar.", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "Form tidak valid.", http.StatusBadRequest)
				return
			}
			cookie, err := r.Cookie(csrfCookie)
			if err != nil || !auth.ValidCSRF(s.secret, cookie.Value, r.PostFormValue("csrf_token")) {
				http.Error(w, "Token CSRF tidak valid. Muat ulang halaman lalu coba lagi.", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// parseRequestForm memarse form urlencoded untuk semua method tidak aman.
// r.ParseForm bawaan hanya memarse body POST/PUT/PATCH, jadi body method
// lain (mis. DELETE) diparse manual; body sudah dibatasi limitBody.
func parseRequestForm(r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		return nil // body sudah diparse ParseForm
	}
	if r.Body == nil {
		return nil
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	values, err := url.ParseQuery(string(data))
	if err != nil {
		return err
	}
	r.PostForm = values
	// Nilai body didahulukan atas query, sama seperti ParseForm.
	merged := make(url.Values, len(values)+len(r.Form))
	for key, vals := range values {
		merged[key] = append([]string{}, vals...)
	}
	for key, vals := range r.Form {
		merged[key] = append(merged[key], vals...)
	}
	r.Form = merged
	return nil
}

// csrfFieldValue mengembalikan nilai field CSRF untuk form, sekaligus
// memastikan cookie CSRF terpasang.
func (s *Server) csrfFieldValue(w http.ResponseWriter, r *http.Request) string {
	if cookie, err := r.Cookie(csrfCookie); err == nil && cookie.Value != "" {
		return auth.CSRFToken(s.secret, cookie.Value)
	}
	token, err := auth.NewToken()
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
	return auth.CSRFToken(s.secret, token)
}

// rotateCSRF mengganti cookie CSRF sesudah login/logout/setup.
func (s *Server) rotateCSRF(w http.ResponseWriter, r *http.Request) {
	token, err := auth.NewToken()
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     csrfCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
	})
}

// forwardedEntries menggabungkan SEMUA baris header forwarded (klien dan
// proxy bisa masing-masing menambah baris sendiri) lalu memecahnya per
// koma, urutan dipertahankan: entri terakhir adalah yang ditulis hop
// terdekat.
func forwardedEntries(r *http.Request, name string) []string {
	var entries []string
	for _, line := range r.Header.Values(name) {
		entries = append(entries, strings.Split(line, ",")...)
	}
	return entries
}

// isHTTPS melaporkan apakah request datang lewat HTTPS, langsung (TLS)
// atau lewat reverse proxy tepercaya (X-Forwarded-Proto). Header proxy
// hanya dipercaya bila TRUST_PROXY aktif; tanpa itu klien bisa memalsukan
// skema dan membuat cookie dipasang Secure di koneksi HTTP biasa. Yang
// dipakai entri TERAKHIR yang valid dari gabungan semua baris header:
// itu yang ditulis satu hop proxy tepercaya, baik proxy menimpa header
// maupun menambah (append) di belakang nilai kiriman klien — prefix
// palsu klien tidak ikut menentukan.
func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !s.trustProxy {
		return false
	}
	entries := forwardedEntries(r, "X-Forwarded-Proto")
	for i := len(entries) - 1; i >= 0; i-- {
		switch strings.ToLower(strings.TrimSpace(entries[i])) {
		case "https":
			return true
		case "http":
			return false
		}
	}
	return false
}

// currentUser mengembalikan pengguna dari cookie sesi, atau nil.
func (s *Server) currentUser(r *http.Request) *store.User {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return nil
	}
	user, err := s.store.UserBySession(r.Context(), auth.HashToken(cookie.Value))
	if err != nil || !user.Active {
		// Akun nonaktif: sesi dianggap tidak ada (SetUserActive juga
		// mencabut sesi di DB; ini penjaga kedua).
		return nil
	}
	return &user
}

// requireAuth mewajibkan login; bila belum ada pengguna sama sekali,
// arahkan ke halaman setup admin pertama.
func (s *Server) requireAuth(next func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := s.currentUser(r)
		if user == nil {
			if n, err := s.store.CountUsers(r.Context()); err == nil && n == 0 {
				http.Redirect(w, r, "/setup", http.StatusSeeOther)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r, user)
	}
}

// requireRole seperti requireAuth, ditambah pembatasan peran (403 bila tidak cocok).
func (s *Server) requireRole(role string, next func(http.ResponseWriter, *http.Request, *store.User)) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request, user *store.User) {
		if user.Role != role {
			s.render(w, r, http.StatusForbidden, "forbidden.html", pageData{
				Title: "Tidak diizinkan",
				User:  viewUser(user),
			})
			return
		}
		next(w, r, user)
	})
}

// startSession membuat sesi baru untuk pengguna dan memasang cookie-nya.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, user store.User) error {
	token, err := auth.NewToken()
	if err != nil {
		return err
	}
	expires := time.Now().Add(sessionTTL)
	if err := s.store.CreateSession(r.Context(), auth.HashToken(token), user, expires); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
		Expires:  expires,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	s.rotateCSRF(w, r)
	return nil
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if err := s.store.Ping(r.Context()); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(map[string]string{"status": "error"})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// Aset statis hanya di-cache lama + immutable bila URL membawa
// ?v=<sidik jari isi saat ini>: isi berubah berarti URL baru, jadi
// entri cache lama tidak pernah dipakai untuk isi baru. Tanpa v atau
// v yang tidak cocok (URL lama/tebakan), respons no-store agar isi
// saat ini tidak terkunci setahun di cache di bawah URL yang salah.
func serveStatic(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	if r.URL.Query().Get("v") == staticVersion {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.Write(body)
}

func (s *Server) handleStyle(w http.ResponseWriter, r *http.Request) {
	serveStatic(w, r, "text/css; charset=utf-8", styleCSS)
}

func (s *Server) handleAppJS(w http.ResponseWriter, r *http.Request) {
	serveStatic(w, r, "text/javascript; charset=utf-8", appJS)
}

// notFound merender halaman 404 Bahasa Indonesia dengan layout panel.
// user boleh nil (pengunjung belum masuk). Saat login, layout memuat
// nama pengguna + token CSRF, jadi respons tidak boleh masuk cache
// (jalur tak dikenal tidak tercakup daftar no-store securityHeaders).
func (s *Server) notFound(w http.ResponseWriter, r *http.Request, user *store.User) {
	if user != nil {
		noStore(w)
	}
	s.render(w, r, http.StatusNotFound, "tidak_ditemukan.html", pageData{
		Title: "Halaman Tidak Ditemukan",
		User:  viewUser(user),
	})
}

// knownPathPatterns adalah bentuk rute panel yang terdaftar. Catch-all
// "/" menelan juga ketidakcocokan method (mis. PUT /logout, GET
// /logout) yang tanpa catch-all dijawab 405 oleh ServeMux; pola ini
// membedakan "rute dikenal, method salah" (405) dari "rute tidak ada"
// (404, mis. /tugas/1/xyz).
var knownPathPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^/$`),
	regexp.MustCompile(`^/(healthz|about|privacy|terms|setup|login|logout|channel|pengaturan|pengguna|log)$`),
	regexp.MustCompile(`^/static/(style\.css|app\.js)$`),
	regexp.MustCompile(`^/tugas(/baru|/\d+|/\d+/(batal|ulangi|jadwal))?$`),
	regexp.MustCompile(`^/api/tugas$`),
	regexp.MustCompile(`^/pengaturan/(kredensial|kredensial-json|sandi)$`),
	regexp.MustCompile(`^/pengguna(/\d+/(sandi|nonaktif|aktif|hapus|putus-channel))?$`),
	regexp.MustCompile(`^/channel/(tautkan|\d+/(cek|putus))$`),
	regexp.MustCompile(`^/oauth/callback$`),
}

// handleNotFound adalah catch-all rute tak dikenal.
func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	for _, pattern := range knownPathPatterns {
		if pattern.MatchString(r.URL.Path) {
			http.Error(w, "Method tidak diizinkan untuk halaman ini.",
				http.StatusMethodNotAllowed)
			return
		}
	}
	s.notFound(w, r, s.currentUser(r))
}

func (s *Server) handlePublic(name, title string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, name, pageData{Title: title, User: viewUser(s.currentUser(r))})
	}
}

// nowTime mengembalikan waktu sekarang (bisa diinjeksi tes).
func (s *Server) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, user *store.User) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := s.store.DeleteSession(r.Context(), auth.HashToken(cookie.Value)); err != nil {
			log.Printf("mencabut sesi saat logout: %v", err)
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isHTTPS(r),
		MaxAge:   -1,
	})
	s.rotateCSRF(w, r)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// clientIP mengambil IP klien untuk kunci rate limit. Default dari
// RemoteAddr dan X-Forwarded-For tidak dipercaya agar rate limit tidak bisa
// dilewati header palsu. Bila TRUST_PROXY aktif (aplikasi hanya bisa
// diakses lewat satu hop reverse proxy tepercaya), entri TERAKHIR yang
// valid dari gabungan semua baris X-Forwarded-For dipakai: itu IP yang
// dilihat/ditulis proxy terdekat, benar baik proxy menimpa header maupun
// menambah (append, mis. nginx $proxy_add_x_forwarded_for / Cloudflare
// Tunnel) di belakang prefix palsu kiriman klien, jadi prefix itu tidak
// bisa dipakai melewati lockout. Rantai multi-hop fail-closed: yang
// terpakai IP hop sebelumnya, klien di belakangnya berbagi kunci (bisa
// saling mengunci, tidak bisa melewati batas). Tanpa entri valid, jatuh
// ke RemoteAddr.
func (s *Server) clientIP(r *http.Request) string {
	if s.trustProxy {
		entries := forwardedEntries(r, "X-Forwarded-For")
		for i := len(entries) - 1; i >= 0; i-- {
			if ip := net.ParseIP(strings.TrimSpace(entries[i])); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

var errInvalidCredentials = errors.New("nama pengguna atau kata sandi salah")
var errAccountInactive = errors.New("akun dinonaktifkan admin")

// authenticate memeriksa nama pengguna + kata sandi. Pengguna yang tidak ada
// tetap diverifikasi terhadap hash dummy agar waktu respons tidak membocorkan
// keberadaan akun.
var dummyHash string

func init() {
	h, err := auth.HashPassword("kata-sandi-dummy-untuk-penyetaraan-waktu")
	if err == nil {
		dummyHash = h
	}
}

func (s *Server) authenticate(ctx context.Context, username, password string) (store.User, error) {
	user, err := s.store.UserByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		auth.VerifyPassword(dummyHash, password)
		return store.User{}, errInvalidCredentials
	}
	if err != nil {
		return store.User{}, err
	}
	if !auth.VerifyPassword(user.PasswordHash, password) {
		return user, errInvalidCredentials
	}
	if !user.Active {
		return user, errAccountInactive
	}
	return user, nil
}
