package web_test

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/awanservers/AwanPlod/internal/web"
)

// uploadCredentialsJSON mengupload file JSON ke form Pengaturan
// dengan token CSRF dari halaman Pengaturan. csrfOverride non-kosong
// mengganti token (untuk tes CSRF salah).
func uploadCredentialsJSON(t *testing.T, c *client, content, csrfOverride string) (*http.Response, string) {
	t.Helper()
	_, body := c.do(http.MethodGet, "/pengaturan", nil)
	csrf := csrfFrom(t, body)
	if csrfOverride != "" {
		csrf = csrfOverride
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("csrf_token", csrf); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile("client_secret_json", "client_secret_123.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(fw, content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/pengaturan/kredensial-json", &buf)
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for name, value := range c.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range resp.Cookies() {
		if cookie.MaxAge < 0 {
			delete(c.cookies, cookie.Name)
		} else {
			c.cookies[cookie.Name] = cookie.Value
		}
	}
	return resp, string(data)
}

func webClientJSON(redirectURIs string) string {
	return `{"web":{"client_id":"` + testClientID + `","project_id":"awanplod","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","client_secret":"` + testClientSecret + `","redirect_uris":[` + redirectURIs + `]}}`
}

func TestUploadJSONWebValidTersimpanTerenkripsi(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)

	// Host permintaan tes example.com: Redirect URI AwanPlod
	// http://example.com/oauth/callback, cocok dengan file.
	resp, _ := uploadCredentialsJSON(t, admin,
		webClientJSON(`"http://example.com/oauth/callback"`), "")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("upload JSON valid = %d, mau 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "flash=kredensial-json-tersimpan") {
		t.Errorf("redirect = %q, mau flash kredensial-json-tersimpan tanpa peringatan", loc)
	}
	creds, err := st.GoogleCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if creds.ClientID != testClientID {
		t.Errorf("ClientID tersimpan = %q, mau %q", creds.ClientID, testClientID)
	}
	if creds.ClientSecretEnc == "" || strings.Contains(creds.ClientSecretEnc, testClientSecret) {
		t.Errorf("ClientSecretEnc tidak terenkripsi: %q", creds.ClientSecretEnc)
	}
	// Secret tidak tampil balik di halaman; log menyebut via file
	// JSON tanpa nilai kredensial.
	_, body := admin.do(http.MethodGet, "/pengaturan", nil)
	if strings.Contains(body, testClientSecret) {
		t.Error("Client Secret tampil di halaman Pengaturan")
	}
	if !strings.Contains(body, "Upload File JSON") {
		t.Error("form Upload File JSON tidak ada di tab Kredensial OAuth")
	}
	entries, err := st.ListActivity(context.Background(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if strings.Contains(e.Message, testClientSecret) || strings.Contains(e.Message, testClientID) {
			t.Errorf("log aktivitas memuat nilai kredensial: %q", e.Message)
		}
		if strings.Contains(e.Message, "via file JSON") {
			found = true
		}
	}
	if !found {
		t.Error("log aktivitas tidak mencatat pembaruan via file JSON")
	}
}

func TestUploadJSONRedirectTidakCocokPeringatan(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)

	resp, _ := uploadCredentialsJSON(t, admin,
		webClientJSON(`"https://lain.example/oauth/callback"`), "")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("upload JSON redirect beda = %d, mau 303 (tetap simpan)", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.Contains(loc, "flash=kredensial-json-redirect") {
		t.Fatalf("redirect = %q, mau flash peringatan redirect", loc)
	}
	if _, err := st.GoogleCredentials(context.Background()); err != nil {
		t.Errorf("kredensial tidak tersimpan padahal redirect beda: %v", err)
	}
	_, body := admin.do(http.MethodGet, strings.Split(loc, "#")[0], nil)
	if !strings.Contains(body, "Peringatan:") ||
		!strings.Contains(body, "http://example.com/oauth/callback") ||
		!strings.Contains(body, "redirect_uri_mismatch") {
		t.Error("peringatan Redirect URI tidak tampil mencolok di tab Kredensial OAuth")
	}
}

func TestUploadJSONDitolak(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantMsg string
	}{
		{"installed desktop",
			`{"installed":{"client_id":"` + testClientID + `","client_secret":"` + testClientSecret + `","redirect_uris":["http://localhost"]}}`,
			"Web application"},
		{"bukan JSON", `ini bukan json`, "bukan JSON yang valid"},
		{"JSON bukan client_secret", `{"foo":"bar"}`, "bukan file client_secret Google"},
		{"client_id hilang",
			`{"web":{"client_secret":"` + testClientSecret + `"}}`, "tidak memuat client_id"},
		{"client_id bukan Google",
			`{"web":{"client_id":"abc123","client_secret":"` + testClientSecret + `"}}`,
			".apps.googleusercontent.com"},
		{"client_secret hilang",
			`{"web":{"client_id":"` + testClientID + `"}}`, "tidak memuat client_secret"},
		{"file terlalu besar",
			webClientJSON(`"http://example.com/oauth/callback"`) + strings.Repeat(" ", 65<<10),
			"terlalu besar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, handler, _ := newGoogleTestServer(t, web.Options{})
			admin := adminClient(t, handler)
			resp, body := uploadCredentialsJSON(t, admin, tc.content, "")
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("upload %s = %d, mau 400", tc.name, resp.StatusCode)
			}
			if !strings.Contains(body, tc.wantMsg) {
				t.Errorf("pesan error tidak memuat %q", tc.wantMsg)
			}
			// Error tampil di dalam panel tab Kredensial OAuth.
			panel := strings.Index(body, `id="panel-oauth"`)
			msgAt := strings.Index(body, tc.wantMsg)
			nextPanel := strings.Index(body, `id="panel-sandi"`)
			if panel < 0 || msgAt < panel || (nextPanel > 0 && msgAt > nextPanel) {
				t.Error("error upload JSON tidak tampil di dalam tab Kredensial OAuth")
			}
			if _, err := st.GoogleCredentials(context.Background()); err == nil {
				t.Error("kredensial tersimpan padahal file ditolak")
			}
		})
	}
}

func TestUploadJSONNonAdminDanCSRF(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	createAccount(t, st, "operator")
	operator := loginAccount(t, handler, "operator")

	resp, _ := uploadCredentialsJSON(t, operator,
		webClientJSON(`"http://example.com/oauth/callback"`), "")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("pengguna upload JSON = %d, mau 403", resp.StatusCode)
	}

	resp, _ = uploadCredentialsJSON(t, admin,
		webClientJSON(`"http://example.com/oauth/callback"`), "token-palsu")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("upload JSON CSRF palsu = %d, mau 403", resp.StatusCode)
	}
	if _, err := st.GoogleCredentials(context.Background()); err == nil {
		t.Error("kredensial tersimpan padahal non-admin/CSRF palsu")
	}
}
