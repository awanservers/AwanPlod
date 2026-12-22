package web_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/web"
)

const (
	adminUser     = "admin"
	adminPassword = "kata-sandi-admin-123"
)

// client adalah klien HTTP sederhana yang menyimpan cookie antar permintaan
// dan tidak mengikuti redirect, agar status redirect bisa diperiksa.
type client struct {
	t       *testing.T
	handler http.Handler
	cookies map[string]string
	headers map[string]string
	// headerLines memasang header yang sama sebagai beberapa baris
	// terpisah (mis. X-Forwarded-For klien + baris tambahan dari proxy).
	headerLines map[string][]string
}

func newClient(t *testing.T, handler http.Handler) *client {
	return &client{t: t, handler: handler, cookies: map[string]string{}}
}

func (c *client) do(method, path string, form url.Values) (*http.Response, string) {
	c.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.RemoteAddr = "192.0.2.10:12345"
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for name, value := range c.headers {
		req.Header.Set(name, value)
	}
	for name, values := range c.headerLines {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	for name, value := range c.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	for _, cookie := range resp.Cookies() {
		if cookie.MaxAge < 0 {
			delete(c.cookies, cookie.Name)
		} else {
			c.cookies[cookie.Name] = cookie.Value
		}
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return resp, string(data)
}

var csrfPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func csrfFrom(t *testing.T, body string) string {
	t.Helper()
	m := csrfPattern.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("token CSRF tidak ditemukan di halaman:\n%s", body)
	}
	return m[1]
}

// setupAdmin menjalankan alur setup admin pertama lewat HTTP.
func setupAdmin(t *testing.T, c *client) {
	t.Helper()
	resp, body := c.do(http.MethodGet, "/setup", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /setup = %d, mau 200", resp.StatusCode)
	}
	resp, _ = c.do(http.MethodPost, "/setup", url.Values{
		"csrf_token":       {csrfFrom(t, body)},
		"username":         {adminUser},
		"password":         {adminPassword},
		"password_confirm": {adminPassword},
	})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("POST /setup = %d ke %q, mau 303 ke /", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// login masuk dengan akun yang diberikan; mengembalikan respons POST /login.
func login(t *testing.T, c *client, username, password string) *http.Response {
	t.Helper()
	resp, body := c.do(http.MethodGet, "/login", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login = %d, mau 200", resp.StatusCode)
	}
	resp, _ = c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrfFrom(t, body)},
		"username":   {username},
		"password":   {password},
	})
	return resp
}

func newTestServer(t *testing.T) (*store.Store, http.Handler) {
	t.Helper()
	return newTestServerOpts(t, web.Options{})
}

func newTestServerOpts(t *testing.T, opts web.Options) (*store.Store, http.Handler) {
	t.Helper()
	if opts.Google == nil {
		// Mock Google bawaan: probe link berbagi form tugas tidak
		// boleh menyentuh internet asli dari tes.
		_, opts.Google = newMockGoogle(t)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := web.New(st, []byte("secret-pengujian-0123456789abcdef0123"), opts)
	if err != nil {
		t.Fatal(err)
	}
	return st, srv.Handler()
}

func TestHalamanPublikDanHealthz(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)

	for _, path := range []string{"/about", "/privacy", "/terms"} {
		resp, body := c.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s tanpa login = %d, mau 200", path, resp.StatusCode)
		}
		for _, link := range []string{`href="/about"`, `href="/privacy"`, `href="/terms"`} {
			if !strings.Contains(body, link) {
				t.Errorf("GET %s tidak menautkan %s", path, link)
			}
		}
	}

	resp, body := c.do(http.MethodGet, "/healthz", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"ok"`) {
		t.Errorf("GET /healthz = %d %q, mau 200 ok", resp.StatusCode, body)
	}

	resp, _ = c.do(http.MethodGet, "/static/style.css", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /static/style.css = %d, mau 200", resp.StatusCode)
	}
}

func TestSetupAdminPertama(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)

	// Belum ada pengguna: beranda dan login mengarah ke setup.
	resp, _ := c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/setup" {
		t.Fatalf("GET / sebelum setup = %d ke %q, mau 303 ke /setup",
			resp.StatusCode, resp.Header.Get("Location"))
	}

	// Validasi: kata sandi pendek dan konfirmasi beda ditolak.
	_, body := c.do(http.MethodGet, "/setup", nil)
	csrf := csrfFrom(t, body)
	resp, _ = c.do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {csrf}, "username": {adminUser},
		"password": {"pendek"}, "password_confirm": {"pendek"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("setup kata sandi pendek = %d, mau 400", resp.StatusCode)
	}
	resp, _ = c.do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {csrf}, "username": {adminUser},
		"password": {adminPassword}, "password_confirm": {"beda-sekali-123"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("setup konfirmasi beda = %d, mau 400", resp.StatusCode)
	}

	setupAdmin(t, c)

	// Sesudah setup langsung masuk dan bisa membuka beranda.
	resp, body = c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Belum ada tugas") {
		t.Errorf("GET / sesudah setup = %d, mau 200 antrean kosong", resp.StatusCode)
	}

	// Setup tertutup sesudah admin ada.
	asing := newClient(t, handler)
	resp, _ = asing.do(http.MethodGet, "/setup", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("GET /setup sesudah ada admin = %d ke %q, mau 303 ke /login",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	_, body = asing.do(http.MethodGet, "/login", nil)
	resp, _ = asing.do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {csrfFrom(t, body)}, "username": {"penyusup"},
		"password": {"kata-sandi-penyusup"}, "password_confirm": {"kata-sandi-penyusup"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /setup sesudah ada admin = %d, mau 403", resp.StatusCode)
	}
}

func TestLoginLogoutDanSesiDicabut(t *testing.T) {
	_, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)

	// Belum login: beranda mengarah ke login.
	resp, _ := c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("GET / tanpa login = %d ke %q, mau 303 ke /login",
			resp.StatusCode, resp.Header.Get("Location"))
	}

	// Kata sandi salah: 401, tidak dapat cookie sesi.
	resp = login(t, c, adminUser, "kata-sandi-salah")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login salah = %d, mau 401", resp.StatusCode)
	}
	if _, ok := c.cookies["awanplod_session"]; ok {
		t.Error("login gagal tidak boleh memberi cookie sesi")
	}

	// Login benar: cookie sesi httpOnly + SameSite.
	resp = login(t, c, adminUser, adminPassword)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("login benar = %d ke %q, mau 303 ke /", resp.StatusCode, resp.Header.Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "awanplod_session" {
			sessionCookie = cookie
		}
	}
	if sessionCookie == nil {
		t.Fatal("cookie sesi tidak dipasang")
	}
	if !sessionCookie.HttpOnly {
		t.Error("cookie sesi harus httpOnly")
	}
	if sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie sesi SameSite = %v, mau Lax", sessionCookie.SameSite)
	}
	oldToken := c.cookies["awanplod_session"]

	resp, body := c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / sesudah login = %d, mau 200", resp.StatusCode)
	}

	// Logout mencabut sesi di server: token lama tidak berlaku lagi.
	resp, _ = c.do(http.MethodPost, "/logout", url.Values{
		"csrf_token": {csrfFrom(t, body)},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /logout = %d, mau 303", resp.StatusCode)
	}
	c.cookies["awanplod_session"] = oldToken // pura-pura cookie lama dipakai lagi
	resp, _ = c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("sesi lama sesudah logout = %d ke %q, mau 303 ke /login",
			resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestCSRFWajibDiSemuaPost(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)

	// POST /setup tanpa token CSRF sama sekali.
	resp, _ := c.do(http.MethodPost, "/setup", url.Values{
		"username": {adminUser}, "password": {adminPassword}, "password_confirm": {adminPassword},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /setup tanpa CSRF = %d, mau 403", resp.StatusCode)
	}

	// Punya cookie CSRF tapi token form palsu.
	_, body := c.do(http.MethodGet, "/setup", nil)
	_ = csrfFrom(t, body)
	resp, _ = c.do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {"palsu"}, "username": {adminUser},
		"password": {adminPassword}, "password_confirm": {adminPassword},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /setup CSRF palsu = %d, mau 403", resp.StatusCode)
	}

	setupAdmin(t, c)
	_, body = c.do(http.MethodGet, "/", nil)
	_ = csrfFrom(t, body)
	resp, _ = c.do(http.MethodPost, "/logout", url.Values{})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /logout tanpa CSRF = %d, mau 403", resp.StatusCode)
	}
	// Masih login karena logout ditolak.
	resp, _ = c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("sesudah logout tanpa CSRF harus tetap login, GET / = %d", resp.StatusCode)
	}
}

func TestRateLimitLogin(t *testing.T) {
	_, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	_, body := c.do(http.MethodGet, "/login", nil)
	csrf := csrfFrom(t, body)
	for i := 0; i < 5; i++ {
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {"salah-terus"},
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("login gagal ke-%d = %d, mau 401", i+1, resp.StatusCode)
		}
	}
	// Percobaan ke-6 diblokir, bahkan dengan kata sandi yang benar.
	resp, _ := c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
	})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("login ke-6 sesudah 5 gagal = %d, mau 429", resp.StatusCode)
	}
}

func TestOperatorTidakBisaAksesPengaturan(t *testing.T) {
	st, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	hash, err := auth.HashPassword("kata-sandi-operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(context.Background(), "operator", hash, store.RoleOperator); err != nil {
		t.Fatal(err)
	}

	operator := newClient(t, handler)
	if resp := login(t, operator, "operator", "kata-sandi-operator"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login operator = %d, mau 303", resp.StatusCode)
	}
	resp, body := operator.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("operator GET / = %d, mau 200", resp.StatusCode)
	}
	if strings.Contains(body, `href="/pengaturan"`) {
		t.Error("menu Pengaturan tidak boleh tampil untuk operator")
	}
	resp, _ = operator.do(http.MethodGet, "/pengaturan", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("operator GET /pengaturan = %d, mau 403", resp.StatusCode)
	}

	admin := newClient(t, handler)
	if resp := login(t, admin, adminUser, adminPassword); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login admin = %d, mau 303", resp.StatusCode)
	}
	resp, _ = admin.do(http.MethodGet, "/pengaturan", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("admin GET /pengaturan = %d, mau 200", resp.StatusCode)
	}
}

// Regresi temuan 1: login salah paralel tidak semuanya diproses —
// reservasi atomik membuat yang melebihi batas langsung 429.
func TestLoginParalelTidakMelewatiRateLimit(t *testing.T) {
	_, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	_, body := c.do(http.MethodGet, "/login", nil)
	csrf := csrfFrom(t, body)
	csrfCookie := c.cookies["awanplod_csrf"]

	const n = 12
	statuses := make(chan int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			form := url.Values{
				"csrf_token": {csrf}, "username": {adminUser}, "password": {"salah-paralel"},
			}
			req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
			req.RemoteAddr = "192.0.2.10:12345"
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.AddCookie(&http.Cookie{Name: "awanplod_csrf", Value: csrfCookie})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			statuses <- rec.Code
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)

	unauthorized, limited := 0, 0
	for status := range statuses {
		switch status {
		case http.StatusUnauthorized:
			unauthorized++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Errorf("status login paralel tak terduga: %d", status)
		}
	}
	if unauthorized != 5 || limited != n-5 {
		t.Errorf("login paralel: 401=%d 429=%d, mau 401=5 429=%d", unauthorized, limited, n-5)
	}
}

// Regresi temuan 2: body raksasa ditolak sebelum parse/CSRF, multipart
// ditolak, dan form sah ukuran deskripsi tugas tetap lolos batas.
func TestBodyRaksasaDanMultipartDitolak(t *testing.T) {
	_, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	_, body := c.do(http.MethodGet, "/login", nil)
	csrf := csrfFrom(t, body)

	raw := func(contentType, payload string) int {
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(payload))
		req.RemoteAddr = "192.0.2.10:12345"
		req.Header.Set("Content-Type", contentType)
		for name, value := range c.cookies {
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	huge := "csrf_token=" + csrf + "&username=" + adminUser + "&password=" + strings.Repeat("a", 200<<10)
	if status := raw("application/x-www-form-urlencoded", huge); status != http.StatusRequestEntityTooLarge {
		t.Errorf("body raksasa = %d, mau 413", status)
	}
	// Batas body berlaku sebelum validasi CSRF: token palsu pun 413, bukan 403.
	hugeBadCSRF := "csrf_token=palsu&password=" + strings.Repeat("a", 200<<10)
	if status := raw("application/x-www-form-urlencoded", hugeBadCSRF); status != http.StatusRequestEntityTooLarge {
		t.Errorf("body raksasa CSRF palsu = %d, mau 413", status)
	}
	if status := raw("multipart/form-data; boundary=x", "--x--\r\n"); status != http.StatusUnsupportedMediaType {
		t.Errorf("multipart = %d, mau 415", status)
	}
	// Field 6000 byte (di atas deskripsi tugas maks 5000) tetap diproses.
	bigField := url.Values{
		"csrf_token": {csrf}, "username": {adminUser},
		"password": {strings.Repeat("a", 6000)},
	}.Encode()
	if status := raw("application/x-www-form-urlencoded", bigField); status != http.StatusUnauthorized {
		t.Errorf("form 6 KiB = %d, mau 401 (diproses, bukan ditolak ukuran)", status)
	}
}

// Regresi temuan 2: POST /setup sesudah tertutup kena rate limit
// (dan tidak hashing — dibuktikan tes internal).
func TestSetupTertutupKenaRateLimit(t *testing.T) {
	_, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	_, body := c.do(http.MethodGet, "/login", nil)
	csrf := csrfFrom(t, body)
	for i := 0; i < 10; i++ {
		resp, _ := c.do(http.MethodPost, "/setup", url.Values{
			"csrf_token": {csrf}, "username": {"penyusup"},
			"password": {"kata-sandi-penyusup"}, "password_confirm": {"kata-sandi-penyusup"},
		})
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("setup tertutup ke-%d = %d, mau 403", i+1, resp.StatusCode)
		}
	}
	resp, _ := c.do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {csrf}, "username": {"penyusup"},
		"password": {"kata-sandi-penyusup"}, "password_confirm": {"kata-sandi-penyusup"},
	})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("setup tertutup ke-11 = %d, mau 429", resp.StatusCode)
	}
}

func csrfCookieSecure(resp *http.Response) (bool, bool) {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "awanplod_csrf" {
			return cookie.Secure, true
		}
	}
	return false, false
}

// Regresi temuan 3 (mode mati): tanpa TRUST_PROXY, X-Forwarded-For tidak
// bisa dipakai melewati rate limit dan X-Forwarded-Proto tidak membuat
// cookie Secure.
func TestTrustProxyMatiHeaderDiabaikan(t *testing.T) {
	_, handler := newTestServer(t)
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	c.headers = map[string]string{"X-Forwarded-Proto": "https"}
	resp, body := c.do(http.MethodGet, "/login", nil)
	if secure, ok := csrfCookieSecure(resp); !ok || secure {
		t.Errorf("cookie CSRF Secure=%v (ada=%v) tanpa TRUST_PROXY, mau false", secure, ok)
	}
	csrf := csrfFrom(t, body)
	for i := 0; i < 5; i++ {
		c.headers["X-Forwarded-For"] = "198.51.100." + string(rune('1'+i))
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {"salah-terus"},
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("login gagal ke-%d = %d, mau 401", i+1, resp.StatusCode)
		}
	}
	// IP palsu baru + kata sandi benar tetap 429: kunci dari RemoteAddr.
	c.headers["X-Forwarded-For"] = "203.0.113.99"
	resp, _ = c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
	})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("login benar dengan XFF palsu = %d, mau 429", resp.StatusCode)
	}
}

// Regresi temuan 3 (mode hidup): dengan TRUST_PROXY, klien berbeda di
// belakang proxy yang sama tidak saling mengunci, dan X-Forwarded-Proto
// https membuat cookie Secure. Yang dipakai entri TERAKHIR: di bawah ini
// 203.0.113.77 adalah prefix kiriman klien dan 198.51.100.1 IP nyata yang
// ditambah (append) proxy tepercaya di belakangnya.
func TestTrustProxyHidupPakaiHeaderProxy(t *testing.T) {
	_, handler := newTestServerOpts(t, web.Options{TrustProxy: true})
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	c.headers = map[string]string{
		"X-Forwarded-For":   "203.0.113.77, 198.51.100.1",
		"X-Forwarded-Proto": "http, https",
	}
	resp, body := c.do(http.MethodGet, "/login", nil)
	if secure, ok := csrfCookieSecure(resp); !ok || !secure {
		t.Errorf("cookie CSRF Secure=%v (ada=%v) dengan TRUST_PROXY+XFP https, mau true", secure, ok)
	}
	csrf := csrfFrom(t, body)
	for i := 0; i < 5; i++ {
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {"salah-terus"},
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("login gagal ke-%d = %d, mau 401", i+1, resp.StatusCode)
		}
	}
	// Klien yang sama tetap terkunci walau kata sandi benar.
	resp, _ = c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
	})
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("login benar dari IP terkunci = %d, mau 429", resp.StatusCode)
	}
	// Klien lain di belakang proxy yang sama tidak ikut terkunci, walau
	// prefix kiriman kliennya sama: kunci dari entri terakhir.
	c.headers["X-Forwarded-For"] = "203.0.113.77, 198.51.100.2"
	resp, _ = c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("login benar dari IP lain = %d, mau 303", resp.StatusCode)
	}
}

// Regresi re-review ronde 2: proxy append (nginx
// $proxy_add_x_forwarded_for, Cloudflare Tunnel) menaruh IP nyata di
// belakang prefix palsu klien. Prefix yang diganti-ganti tidak boleh
// melewati lockout IP nyata (entri terakhir).
func TestTrustProxyPrefixPalsuTidakMelewatiLockout(t *testing.T) {
	_, handler := newTestServerOpts(t, web.Options{TrustProxy: true})
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	c.headers = map[string]string{"X-Forwarded-For": "198.51.100.1"}
	_, body := c.do(http.MethodGet, "/login", nil)
	csrf := csrfFrom(t, body)
	for i := 0; i < 5; i++ {
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {"salah-terus"},
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("login gagal ke-%d = %d, mau 401", i+1, resp.StatusCode)
		}
	}
	// Kata sandi benar + prefix palsu berapa pun: IP nyata (terakhir)
	// tetap terkunci.
	for _, xff := range []string{
		"203.0.113.77, 198.51.100.1",
		"203.0.113.78, 203.0.113.79, 198.51.100.1",
	} {
		c.headers["X-Forwarded-For"] = xff
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
		})
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Errorf("login benar XFF %q = %d, mau 429 (prefix palsu tidak melewati lockout)", xff, resp.StatusCode)
		}
	}
	// IP nyata lain (entri terakhir beda) tidak ikut terkunci.
	c.headers["X-Forwarded-For"] = "203.0.113.77, 198.51.100.2"
	resp, _ := c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("login benar IP nyata lain = %d, mau 303", resp.StatusCode)
	}
}

// Regresi re-review ronde 2: X-Forwarded-For bisa datang sebagai dua
// baris header terpisah (baris klien + baris tambahan proxy). Semua baris
// digabung; entri terakhir yang menentukan, bukan baris pertama.
func TestTrustProxyDuaBarisHeaderXFF(t *testing.T) {
	_, handler := newTestServerOpts(t, web.Options{TrustProxy: true})
	setupAdmin(t, newClient(t, handler))

	c := newClient(t, handler)
	c.headers = map[string]string{"X-Forwarded-For": "198.51.100.1"}
	_, body := c.do(http.MethodGet, "/login", nil)
	csrf := csrfFrom(t, body)
	for i := 0; i < 5; i++ {
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {"salah-terus"},
		})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("login gagal ke-%d = %d, mau 401", i+1, resp.StatusCode)
		}
	}
	c.headers = nil
	// Baris pertama palsu, baris kedua IP nyata terkunci: tetap 429.
	for _, lines := range [][]string{
		{"203.0.113.77", "198.51.100.1"},
		{"203.0.113.78, 203.0.113.79", "198.51.100.1"},
	} {
		c.headerLines = map[string][]string{"X-Forwarded-For": lines}
		resp, _ := c.do(http.MethodPost, "/login", url.Values{
			"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
		})
		if resp.StatusCode != http.StatusTooManyRequests {
			t.Errorf("login benar XFF dua baris %q = %d, mau 429", lines, resp.StatusCode)
		}
	}
	// Gabungan semua baris: entri terakhir IP lain menang walau baris
	// pertama memuat IP yang terkunci.
	c.headerLines = map[string][]string{
		"X-Forwarded-For": {"198.51.100.1", "203.0.113.77, 198.51.100.2"},
	}
	resp, _ := c.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrf}, "username": {adminUser}, "password": {adminPassword},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("login benar XFF dua baris IP terakhir lain = %d, mau 303", resp.StatusCode)
	}
}

// Regresi re-review ronde 2: X-Forwarded-Proto gabungan (koma maupun dua
// baris) memakai entri terakhir yang ditulis proxy, bukan prefix klien.
func TestTrustProxyXForwardedProtoGabungan(t *testing.T) {
	_, handler := newTestServerOpts(t, web.Options{TrustProxy: true})
	setupAdmin(t, newClient(t, handler))

	cases := []struct {
		line  string
		lines []string
		want  bool
	}{
		{line: "https", want: true},
		{line: "http", want: false},
		{line: "http, https", want: true},
		{line: "https, http", want: false},
		{lines: []string{"http", "https"}, want: true},
		{lines: []string{"https", "http"}, want: false},
	}
	for _, tc := range cases {
		c := newClient(t, handler)
		if tc.lines != nil {
			c.headerLines = map[string][]string{"X-Forwarded-Proto": tc.lines}
		} else {
			c.headers = map[string]string{"X-Forwarded-Proto": tc.line}
		}
		resp, _ := c.do(http.MethodGet, "/login", nil)
		if secure, ok := csrfCookieSecure(resp); !ok || secure != tc.want {
			t.Errorf("XFP line=%q lines=%q: cookie CSRF Secure=%v (ada=%v), mau %v",
				tc.line, tc.lines, secure, ok, tc.want)
		}
	}
}

// Minor ronde 2: kredensial hanya dari body form. Kata sandi benar di
// query string tidak boleh membuat login/setup berhasil.
func TestKredensialDiQueryTidakDipakai(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)

	// Setup: kata sandi hanya di query -> ditolak, admin belum dibuat.
	_, body := c.do(http.MethodGet, "/setup", nil)
	resp, _ := c.do(http.MethodPost,
		"/setup?password="+url.QueryEscape(adminPassword)+"&password_confirm="+url.QueryEscape(adminPassword),
		url.Values{"csrf_token": {csrfFrom(t, body)}, "username": {adminUser}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("setup kata sandi di query = %d, mau 400", resp.StatusCode)
	}
	resp, _ = c.do(http.MethodGet, "/setup", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /setup sesudah setup query gagal = %d, mau 200 (admin belum dibuat)", resp.StatusCode)
	}

	setupAdmin(t, c)

	// Login: kata sandi benar hanya di query -> 401, tanpa cookie sesi.
	asing := newClient(t, handler)
	_, body = asing.do(http.MethodGet, "/login", nil)
	resp, _ = asing.do(http.MethodPost,
		"/login?password="+url.QueryEscape(adminPassword),
		url.Values{"csrf_token": {csrfFrom(t, body)}, "username": {adminUser}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login kata sandi di query = %d, mau 401", resp.StatusCode)
	}
	if _, ok := asing.cookies["awanplod_session"]; ok {
		t.Error("login kata sandi di query tidak boleh memberi cookie sesi")
	}
}

// Minor: CSRF wajib untuk semua method tidak aman, bukan hanya POST.
func TestCSRFMethodTidakAmanLain(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)
	setupAdmin(t, c)
	_, body := c.do(http.MethodGet, "/", nil)
	csrf := csrfFrom(t, body)

	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		resp, _ := c.do(method, "/logout", url.Values{})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s /logout tanpa CSRF = %d, mau 403", method, resp.StatusCode)
		}
		resp, _ = c.do(method, "/logout", url.Values{"csrf_token": {csrf}})
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /logout CSRF sah = %d, mau 405 (lolos CSRF, tak ada rute)", method, resp.StatusCode)
		}
	}
	// Sesi masih hidup: tidak ada logout yang benar-benar jalan.
	resp, _ := c.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET / sesudah percobaan method lain = %d, mau 200", resp.StatusCode)
	}
}

// Minor: halaman auth tidak boleh masuk cache.
func TestCacheControlNoStoreHalamanAuth(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)

	resp, _ := c.do(http.MethodGet, "/setup", nil)
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /setup Cache-Control = %q, mau no-store", got)
	}
	setupAdmin(t, c)

	asing := newClient(t, handler)
	resp, body := asing.do(http.MethodGet, "/login", nil)
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /login Cache-Control = %q, mau no-store", got)
	}
	resp, _ = asing.do(http.MethodPost, "/login", url.Values{
		"csrf_token": {csrfFrom(t, body)}, "username": {adminUser}, "password": {"salah"},
	})
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("POST /login gagal Cache-Control = %q, mau no-store", got)
	}

	// Penolakan middleware (403 CSRF, 413 body raksasa, 415 multipart)
	// pada /login dan /setup juga no-store, walau handler tidak jalan.
	raw := func(path, contentType, payload string) *http.Response {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
		req.RemoteAddr = "192.0.2.10:12345"
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result()
	}
	for _, path := range []string{"/login", "/setup"} {
		cases := []struct {
			contentType string
			payload     string
			want        int
		}{
			{"application/x-www-form-urlencoded", "username=" + adminUser + "&password=salah", http.StatusForbidden},
			{"application/x-www-form-urlencoded", "password=" + strings.Repeat("a", 200<<10), http.StatusRequestEntityTooLarge},
			{"multipart/form-data; boundary=x", "--x--\r\n", http.StatusUnsupportedMediaType},
		}
		for _, tc := range cases {
			resp := raw(path, tc.contentType, tc.payload)
			if resp.StatusCode != tc.want {
				t.Errorf("POST %s (%s) = %d, mau %d", path, tc.contentType, resp.StatusCode, tc.want)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("POST %s status %d Cache-Control = %q, mau no-store", path, resp.StatusCode, got)
			}
		}
	}
}
