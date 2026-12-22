package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

func newInternalServer(t *testing.T) (*store.Store, *Server) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := New(st, []byte("secret-pengujian-0123456789abcdef0123"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	return st, srv
}

var internalCSRFPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

// Regresi temuan 2: POST /setup sesudah admin ada ditolak SEBELUM hashing
// argon2id — dibuktikan dengan penghitung panggilan hash, bukan timing.
func TestSetupTertutupTidakHashing(t *testing.T) {
	_, srv := newInternalServer(t)
	handler := srv.Handler()

	do := func(method, path string, form url.Values, cookies map[string]string) (*http.Response, string) {
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, body)
		req.RemoteAddr = "192.0.2.10:12345"
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for name, value := range cookies {
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result(), rec.Body.String()
	}
	collect := func(resp *http.Response, cookies map[string]string) {
		for _, cookie := range resp.Cookies() {
			cookies[cookie.Name] = cookie.Value
		}
	}

	// Setup pertama sah: hashing jalan tepat sekali.
	cookies := map[string]string{}
	resp, body := do(http.MethodGet, "/setup", nil, cookies)
	collect(resp, cookies)
	hashCalls := 0
	realHash := srv.hashPassword
	srv.hashPassword = func(password string) (string, error) {
		hashCalls++
		return realHash(password)
	}
	m := internalCSRFPattern.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("token CSRF tidak ditemukan")
	}
	resp, _ = do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {m[1]}, "username": {"admin"},
		"password": {"kata-sandi-admin-123"}, "password_confirm": {"kata-sandi-admin-123"},
	}, cookies)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /setup pertama = %d, mau 303", resp.StatusCode)
	}
	if hashCalls != 1 {
		t.Fatalf("hashing setup pertama = %d kali, mau 1", hashCalls)
	}

	// Setup kedua (tertutup): 403 dan hashing tidak jalan lagi.
	asing := map[string]string{}
	resp, body = do(http.MethodGet, "/login", nil, asing)
	collect(resp, asing)
	m = internalCSRFPattern.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("token CSRF tidak ditemukan")
	}
	resp, _ = do(http.MethodPost, "/setup", url.Values{
		"csrf_token": {m[1]}, "username": {"penyusup"},
		"password": {"kata-sandi-penyusup"}, "password_confirm": {"kata-sandi-penyusup"},
	}, asing)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /setup tertutup = %d, mau 403", resp.StatusCode)
	}
	if hashCalls != 1 {
		t.Errorf("hashing sesudah setup tertutup = %d kali, mau tetap 1 (tidak hashing)", hashCalls)
	}
}

// Regresi temuan 2: http.Server punya timeout baca/tulis/idle selain header.
func TestHTTPServerTimeout(t *testing.T) {
	_, srv := newInternalServer(t)
	httpServer := srv.HTTPServer(":0")
	if httpServer.ReadHeaderTimeout != 10*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, mau 10s", httpServer.ReadHeaderTimeout)
	}
	if httpServer.ReadTimeout <= 0 || httpServer.WriteTimeout <= 0 || httpServer.IdleTimeout <= 0 {
		t.Errorf("timeout belum lengkap: read=%v write=%v idle=%v",
			httpServer.ReadTimeout, httpServer.WriteTimeout, httpServer.IdleTimeout)
	}
}

// Minor: data halaman tidak membawa PasswordHash ke template.
func TestPageDataTanpaPasswordHash(t *testing.T) {
	userField, _ := reflect.TypeOf(pageData{}).FieldByName("User")
	userType := userField.Type.Elem()
	if _, ok := userType.FieldByName("PasswordHash"); ok {
		t.Error("pageData.User tidak boleh punya field PasswordHash")
	}
}

// Regresi temuan 4: nama pengguna raksasa tidak menjadi kunci limiter apa
// adanya.
func TestLoginKeyUsernameRaksasaTerbatas(t *testing.T) {
	_, srv := newInternalServer(t)
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	key := srv.loginKey(req, strings.Repeat("a", 64<<10))
	if len(key) > 128 {
		t.Errorf("kunci login %d byte, mau <= 128", len(key))
	}
	// Nama berbeda tetap kunci berbeda.
	other := srv.loginKey(req, strings.Repeat("b", 64<<10))
	if key == other {
		t.Error("nama pengguna raksasa berbeda tidak boleh jadi kunci sama")
	}
}

// Minor: refreshTokenStillUsed fail-closed — daftar baris gagal dibaca
// berarti anggap token masih dipakai, jangan revoke ke Google.
func TestRefreshTokenStillUsedFailClosed(t *testing.T) {
	st, srv := newInternalServer(t)
	if srv.refreshTokenStillUsed(t.Context(), "token-apa-pun") {
		t.Error("database kosong terbaca: token tidak dipakai siapa pun, mau false")
	}
	// Tutup database: pembacaan daftar gagal.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if !srv.refreshTokenStillUsed(t.Context(), "token-apa-pun") {
		t.Error("error baca daftar harus fail-closed (true = jangan revoke)")
	}
}
