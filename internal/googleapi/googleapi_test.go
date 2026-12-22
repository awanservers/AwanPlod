package googleapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/awanservers/AwanPlod/internal/googleapi"
)

func TestAuthCodeURL(t *testing.T) {
	client := &googleapi.Client{}
	raw := client.AuthCodeURL("client-123", "https://awanplod.awanservers.com/oauth/callback",
		"state-abc", googleapi.ChannelScopes)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme+"://"+u.Host+u.Path != googleapi.DefaultAuthURL {
		t.Errorf("URL otorisasi = %s, mau %s", raw, googleapi.DefaultAuthURL)
	}
	q := u.Query()
	for key, want := range map[string]string{
		"client_id":     "client-123",
		"redirect_uri":  "https://awanplod.awanservers.com/oauth/callback",
		"response_type": "code",
		"state":         "state-abc",
		"access_type":   "offline",
		"prompt":        "consent",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("param %s = %q, mau %q", key, got, want)
		}
	}
	scope := q.Get("scope")
	for _, want := range []string{"youtube.upload", "youtube.force-ssl", "youtube.readonly", "yt-analytics.readonly"} {
		if !strings.Contains(scope, want) {
			t.Errorf("scope channel %q tidak mengandung %s", scope, want)
		}
	}
	if strings.Contains(scope, "drive") {
		t.Errorf("scope channel tidak boleh mengandung drive: %q", scope)
	}

	// Scope penautan persis empat (termasuk analytics Laporan),
	// tanpa Drive. Scope wajib upload tetap tiga agar token lama
	// tanpa analytics tidak rusak.
	if len(googleapi.ChannelScopes) != 4 {
		t.Errorf("ChannelScopes = %v, mau tepat 4 scope", googleapi.ChannelScopes)
	}
	if len(googleapi.UploadScopes) != 3 {
		t.Errorf("UploadScopes = %v, mau tepat 3 scope tanpa analytics", googleapi.UploadScopes)
	}
}

// mockTokenServer mencatat form terakhir dan menjawab sesuai grant_type.
func mockGoogleServer(t *testing.T, handler http.HandlerFunc) (*googleapi.Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &googleapi.Client{
		TokenURL:       srv.URL + "/token",
		RevokeURL:      srv.URL + "/revoke",
		YouTubeBaseURL: srv.URL + "/youtube",
	}, srv
}

func TestExchangeDanRefreshToken(t *testing.T) {
	var forms []url.Values
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		forms = append(forms, form)
		if strings.Contains(r.URL.String(), "rahasia") {
			t.Errorf("secret/token bocor ke URL: %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		if form.Get("grant_type") == "authorization_code" {
			io.WriteString(w, `{"access_token":"akses-1","refresh_token":"refresh-rahasia","expires_in":3599}`)
		} else {
			io.WriteString(w, `{"access_token":"akses-2","expires_in":3599}`)
		}
	})
	ctx := context.Background()

	tokens, err := client.ExchangeCode(ctx, "client-123", "secret-rahasia", "code-1",
		"https://awanplod.awanservers.com/oauth/callback")
	if err != nil {
		t.Fatal(err)
	}
	if tokens.AccessToken != "akses-1" || tokens.RefreshToken != "refresh-rahasia" {
		t.Errorf("tokens = %+v", tokens)
	}
	if forms[0].Get("client_secret") != "secret-rahasia" ||
		forms[0].Get("redirect_uri") != "https://awanplod.awanservers.com/oauth/callback" {
		t.Errorf("form exchange salah: %v", forms[0])
	}

	tokens, err = client.RefreshAccessToken(ctx, "client-123", "secret-rahasia", "refresh-rahasia")
	if err != nil {
		t.Fatal(err)
	}
	if tokens.AccessToken != "akses-2" {
		t.Errorf("access token refresh = %q", tokens.AccessToken)
	}
	if forms[1].Get("grant_type") != "refresh_token" || forms[1].Get("refresh_token") != "refresh-rahasia" {
		t.Errorf("form refresh salah: %v", forms[1])
	}
}

func TestErrorGoogleDipetakanTanpaBocor(t *testing.T) {
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		// Deskripsi mentah sengaja mengandung nilai sensitif: tidak boleh
		// diteruskan ke pesan error kita.
		io.WriteString(w, `{"error":"invalid_grant","error_description":"token refresh-rahasia secret-rahasia mati"}`)
	})
	_, err := client.RefreshAccessToken(context.Background(), "client-123", "secret-rahasia", "refresh-rahasia")
	if err == nil {
		t.Fatal("refresh invalid_grant harus error")
	}
	if !googleapi.IsInvalidGrant(err) {
		t.Errorf("IsInvalidGrant(%v) = false, mau true", err)
	}
	if !strings.Contains(err.Error(), "Tautkan ulang") {
		t.Errorf("pesan invalid_grant harus menyuruh tautkan ulang: %q", err.Error())
	}
	if strings.Contains(err.Error(), "refresh-rahasia") || strings.Contains(err.Error(), "secret-rahasia") {
		t.Errorf("pesan error membocorkan token/secret: %q", err.Error())
	}
}

func TestErrorKuotaDanIdentitas(t *testing.T) {
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/youtube/channels":
			if r.Header.Get("Authorization") != "Bearer akses-1" {
				t.Errorf("header Authorization = %q", r.Header.Get("Authorization"))
			}
			if r.URL.Query().Get("mine") != "true" {
				t.Errorf("channels.list tanpa mine=true: %s", r.URL)
			}
			io.WriteString(w, `{"items":[{"id":"UC123","snippet":{"title":"Channel Satu","customUrl":"@ChannelSatu"}},{"id":"UC456","snippet":{"title":"Channel Dua"}}]}`)
		case "/revoke":
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			if form.Get("token") != "refresh-rahasia" {
				t.Errorf("revoke token di body = %q", form.Get("token"))
			}
			if strings.Contains(r.URL.String(), "refresh-rahasia") {
				t.Error("token revoke bocor ke URL")
			}
			w.WriteHeader(http.StatusOK)
		}
	})
	ctx := context.Background()

	channels, err := client.ListMyChannels(ctx, "akses-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(channels) != 2 || channels[0].ID != "UC123" || channels[0].Handle != "ChannelSatu" || channels[1].Title != "Channel Dua" || channels[1].Handle != "" {
		t.Errorf("channels = %+v", channels)
	}

	if err := client.Revoke(ctx, "refresh-rahasia"); err != nil {
		t.Fatal(err)
	}
}

func TestErrorAPIKuota(t *testing.T) {
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":{"code":403,"message":"quota","errors":[{"reason":"quotaExceeded"}]}}`)
	})
	_, err := client.ListMyChannels(context.Background(), "akses-1")
	if err == nil || !strings.Contains(err.Error(), "Kuota") {
		t.Errorf("error kuota = %v, mau pesan kuota bahasa manusia", err)
	}
	if googleapi.IsInvalidGrant(err) {
		t.Error("error kuota bukan invalid_grant")
	}
}

// Scope yang benar-benar diberikan Google divalidasi: absen = sama
// dengan diminta (RFC 6749) diterima, ada-tapi-sebagian/kosong ditolak,
// penuh (termasuk scope ekstra) diterima.
func TestCheckScopes(t *testing.T) {
	cases := []struct {
		name    string
		tokens  googleapi.Tokens
		wantErr bool
	}{
		{"absen diterima", googleapi.Tokens{}, false},
		{"ada tapi kosong ditolak", googleapi.Tokens{ScopePresent: true, Scope: ""}, true},
		{"sebagian readonly saja ditolak", googleapi.Tokens{ScopePresent: true,
			Scope: "https://www.googleapis.com/auth/youtube.readonly"}, true},
		{"kurang force-ssl ditolak", googleapi.Tokens{ScopePresent: true,
			Scope: "https://www.googleapis.com/auth/youtube.upload https://www.googleapis.com/auth/youtube.readonly"}, true},
		{"penuh diterima", googleapi.Tokens{ScopePresent: true,
			Scope: "https://www.googleapis.com/auth/youtube.upload https://www.googleapis.com/auth/youtube.force-ssl https://www.googleapis.com/auth/youtube.readonly https://www.googleapis.com/auth/yt-analytics.readonly"}, false},
		{"penuh plus ekstra diterima", googleapi.Tokens{ScopePresent: true,
			Scope: "openid https://www.googleapis.com/auth/youtube.readonly https://www.googleapis.com/auth/youtube.upload https://www.googleapis.com/auth/youtube.force-ssl https://www.googleapis.com/auth/yt-analytics.readonly"}, false},
	}
	for _, tc := range cases {
		err := tc.tokens.CheckScopes(googleapi.ChannelScopes)
		if tc.wantErr && err == nil {
			t.Errorf("%s: CheckScopes = nil, mau error", tc.name)
		}
		if tc.wantErr && !googleapi.IsInsufficientScope(err) {
			t.Errorf("%s: error = %v, mau insufficient_scope", tc.name, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: CheckScopes = %v, mau nil", tc.name, err)
		}
	}
}

// Field scope di respons token: kehadirannya terdeteksi, bukan hanya
// nilainya, agar absen tidak disamakan dengan ada-tapi-kosong.
func TestScopePresentDariResponsToken(t *testing.T) {
	responses := []string{
		`{"access_token":"akses-1","expires_in":3599}`,
		`{"access_token":"akses-1","expires_in":3599,"scope":""}`,
		`{"access_token":"akses-1","expires_in":3599,"scope":"https://www.googleapis.com/auth/youtube.readonly"}`,
	}
	wantPresent := []bool{false, true, true}
	for i, resp := range responses {
		client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, resp)
		})
		tokens, err := client.RefreshAccessToken(context.Background(), "client-123", "secret", "refresh")
		if err != nil {
			t.Fatal(err)
		}
		if tokens.ScopePresent != wantPresent[i] {
			t.Errorf("respons %d ScopePresent = %v, mau %v", i, tokens.ScopePresent, wantPresent[i])
		}
	}
}
