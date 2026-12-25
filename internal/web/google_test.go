package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/web"
)

const (
	testClientID     = "123456789-abc.apps.googleusercontent.com"
	testClientSecret = "GOCSPX-secret-rahasia-123"
	testRefreshToken = "1//refresh-token-rahasia-xyz"
	testSecret       = "secret-pengujian-0123456789abcdef0123"
)

// mockGoogle meniru endpoint Google yang dipakai Task 2.
type mockGoogle struct {
	mu           sync.Mutex
	refreshToken string // dikembalikan saat tukar code; kosong = Google tidak memberi
	refreshError string // kode error saat grant refresh_token, mis. invalid_grant
	// exchangeScope/refreshScope: nil = field scope absen di respons
	// token (berarti sama dengan yang diminta, RFC 6749); non-nil =
	// field scope ada dengan nilai itu, termasuk sebagian/kosong.
	exchangeScope       *string
	refreshScope        *string
	rotatedRefreshToken string // refresh_token baru pada grant refresh_token; kosong = tidak rotasi
	channels            []googleapi.Channel
	playlists           []googleapi.Playlist
	playlistsFail       bool
	// Fixture menu Laporan.
	reportVideos   []googleapi.VideoInfo
	reportMetrics  map[string]googleapi.VideoMetrics
	reportTraffic  map[string][]googleapi.TrafficSource
	subsTotal      int64
	subsGained     int64
	subsLost       int64
	analyticsFail  bool
	analyticsQuery url.Values
	reportHits     int
	// Fixture Reporting API (impressions/CTR).
	reachJobExists  bool
	reachJobCreates int
	reachJobCreate  string // createTime job; kosong = taskNow
	reachJobExpire  string
	reachReports    []map[string]any // id/startTime/endTime/createTime; downloadUrl diisi handler
	reachCSV        map[string]string
	revokedTokens   []string
	// privateFileIDs: file link berbagi yang menjawab halaman HTML
	// login di endpoint usercontent (link belum anyone-with-link).
	privateFileIDs map[string]bool
	probeHits      int
	exchangeForms  []url.Values
}

func scopePtr(scope string) *string { return &scope }

func newMockGoogle(t *testing.T) (*mockGoogle, *googleapi.Client) {
	t.Helper()
	mock := &mockGoogle{
		refreshToken:   testRefreshToken,
		channels:       []googleapi.Channel{{ID: "UC123", Title: "Channel Satu"}},
		privateFileIDs: map[string]bool{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mock.mu.Lock()
		defer mock.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/reporting/download/") {
			w.Header().Set("Content-Type", "text/csv")
			io.WriteString(w, mock.reachCSV[strings.TrimPrefix(r.URL.Path, "/reporting/download/")])
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			switch form.Get("grant_type") {
			case "authorization_code":
				mock.exchangeForms = append(mock.exchangeForms, form)
				resp := map[string]any{"access_token": "akses-1", "expires_in": 3599}
				if mock.refreshToken != "" {
					resp["refresh_token"] = mock.refreshToken
				}
				if mock.exchangeScope != nil {
					resp["scope"] = *mock.exchangeScope
				}
				json.NewEncoder(w).Encode(resp)
			case "refresh_token":
				if mock.refreshError != "" {
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, `{"error":%q,"error_description":"detail mentah"}`, mock.refreshError)
					return
				}
				resp := map[string]any{"access_token": "akses-2", "expires_in": 3599}
				if mock.refreshScope != nil {
					resp["scope"] = *mock.refreshScope
				}
				if mock.rotatedRefreshToken != "" {
					resp["refresh_token"] = mock.rotatedRefreshToken
				}
				json.NewEncoder(w).Encode(resp)
			default:
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"invalid_request"}`)
			}
		case "/youtube/channels":
			items := []map[string]any{}
			for _, ch := range mock.channels {
				subs := mock.subsTotal
				if subs == 0 {
					subs = 1234
				}
				items = append(items, map[string]any{
					"id":             ch.ID,
					"snippet":        map[string]any{"title": ch.Title, "customUrl": "@" + ch.Handle},
					"contentDetails": map[string]any{"relatedPlaylists": map[string]any{"uploads": "UUuploads"}},
					"statistics":     map[string]any{"subscriberCount": fmt.Sprint(subs), "hiddenSubscriberCount": false},
				})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case "/youtube/playlistItems":
			mock.reportHits++
			items := []map[string]any{}
			for _, v := range mock.reportVideos {
				items = append(items, map[string]any{
					"contentDetails": map[string]any{"videoId": v.ID},
				})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case "/youtube/videos":
			want := map[string]bool{}
			for _, id := range strings.Split(r.URL.Query().Get("id"), ",") {
				want[id] = true
			}
			items := []map[string]any{}
			for _, v := range mock.reportVideos {
				if !want[v.ID] {
					continue
				}
				status := map[string]any{"privacyStatus": v.Privacy}
				if !v.PublishAt.IsZero() {
					status["publishAt"] = v.PublishAt.UTC().Format(time.RFC3339)
				}
				if v.UploadStatus != "" {
					status["uploadStatus"] = v.UploadStatus
				}
				if v.RejectionReason != "" {
					status["rejectionReason"] = v.RejectionReason
				}
				if v.FailureReason != "" {
					status["failureReason"] = v.FailureReason
				}
				contentDetails := map[string]any{"licensedContent": v.LicensedContent}
				if len(v.RegionBlocked) > 0 || len(v.RegionAllowed) > 0 {
					contentDetails["regionRestriction"] = map[string]any{
						"blocked": v.RegionBlocked, "allowed": v.RegionAllowed}
				}
				if v.AgeRestricted {
					contentDetails["contentRating"] = map[string]any{"ytRating": "ytAgeRestricted"}
				}
				items = append(items, map[string]any{
					"id": v.ID,
					"snippet": map[string]any{"title": v.Title,
						"publishedAt": v.PublishedAt.UTC().Format(time.RFC3339)},
					"status":         status,
					"contentDetails": contentDetails,
					"statistics": map[string]any{
						"viewCount": fmt.Sprint(v.ViewCount),
						"likeCount": fmt.Sprint(v.LikeCount),
					},
				})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case "/analytics/reports":
			if mock.analyticsFail {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, `{"error":{"code":403,"errors":[{"reason":"insufficientPermissions"}]}}`)
				return
			}
			dimensions := r.URL.Query().Get("dimensions")
			if dimensions == "video" {
				mock.analyticsQuery = r.URL.Query()
			}
			if strings.Contains(dimensions, "insightTrafficSourceType") {
				rows := []any{}
				for id, sources := range mock.reportTraffic {
					for _, src := range sources {
						rows = append(rows, []any{id, src.Source, src.Views})
					}
				}
				json.NewEncoder(w).Encode(map[string]any{
					"columnHeaders": []map[string]any{
						{"name": "video"}, {"name": "insightTrafficSourceType"}, {"name": "views"}},
					"rows": rows,
				})
				return
			}
			if dimensions == "" {
				json.NewEncoder(w).Encode(map[string]any{
					"columnHeaders": []map[string]any{
						{"name": "subscribersGained"}, {"name": "subscribersLost"}},
					"rows": []any{[]any{mock.subsGained, mock.subsLost}},
				})
				return
			}
			rows := []any{}
			for id, m := range mock.reportMetrics {
				rows = append(rows, []any{id, m.Views, m.EstimatedMinutesWatch,
					m.AverageViewDuration, m.AverageViewPercentage, m.SubscribersGained, m.Likes})
			}
			json.NewEncoder(w).Encode(map[string]any{
				"columnHeaders": []map[string]any{
					{"name": "video"}, {"name": "views"},
					{"name": "estimatedMinutesWatched"}, {"name": "averageViewDuration"},
					{"name": "averageViewPercentage"}, {"name": "subscribersGained"},
					{"name": "likes"},
				},
				"rows": rows,
			})
		case "/reporting/jobs":
			if r.Method == http.MethodPost {
				mock.reachJobCreates++
				mock.reachJobExists = true
				createTime := mock.reachJobCreate
				if createTime == "" {
					createTime = taskNow.Format(time.RFC3339)
				}
				job := map[string]any{
					"id": "job1", "reportTypeId": "channel_reach_basic_a1",
					"createTime": createTime}
				if mock.reachJobExpire != "" {
					job["expireTime"] = mock.reachJobExpire
				}
				json.NewEncoder(w).Encode(job)
				return
			}
			jobs := []any{}
			if mock.reachJobExists {
				createTime := mock.reachJobCreate
				if createTime == "" {
					createTime = taskNow.Format(time.RFC3339)
				}
				job := map[string]any{
					"id": "job1", "reportTypeId": "channel_reach_basic_a1",
					"createTime": createTime}
				if mock.reachJobExpire != "" {
					job["expireTime"] = mock.reachJobExpire
				}
				jobs = append(jobs, job)
			}
			json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
		case "/reporting/jobs/job1/reports":
			reports := []any{}
			for _, rep := range mock.reachReports {
				clone := map[string]any{}
				for k, v := range rep {
					clone[k] = v
				}
				clone["downloadUrl"] = "http://" + r.Host + "/reporting/download/" + fmt.Sprint(rep["id"])
				reports = append(reports, clone)
			}
			json.NewEncoder(w).Encode(map[string]any{"reports": reports})
		case "/youtube/playlists":
			if mock.playlistsFail {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":{"code":500,"errors":[{"reason":"backendError"}]}}`)
				return
			}
			items := []map[string]any{}
			for _, pl := range mock.playlists {
				items = append(items, map[string]any{
					"id":      pl.ID,
					"snippet": map[string]any{"title": pl.Title},
					"status":  map[string]any{"privacyStatus": pl.Privacy},
				})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case "/usercontent/download":
			// Probe link berbagi form tugas: Range kecil.
			mock.probeHits++
			if mock.privateFileIDs[r.URL.Query().Get("id")] {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				io.WriteString(w, "<!DOCTYPE html><html><body>Sign in</body></html>")
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Range", "bytes 0-1023/1048576")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, strings.Repeat("x", 1024))
		case "/revoke":
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			mock.revokedTokens = append(mock.revokedTokens, form.Get("token"))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return mock, &googleapi.Client{
		AuthURL:             srv.URL + "/auth",
		TokenURL:            srv.URL + "/token",
		RevokeURL:           srv.URL + "/revoke",
		YouTubeBaseURL:      srv.URL + "/youtube",
		AnalyticsBaseURL:    srv.URL + "/analytics",
		ReportingBaseURL:    srv.URL + "/reporting",
		DriveUserContentURL: srv.URL + "/usercontent/download",
	}
}

func (m *mockGoogle) revoked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string{}, m.revokedTokens...)
}

func newGoogleTestServer(t *testing.T, opts web.Options) (*store.Store, http.Handler, *mockGoogle) {
	t.Helper()
	mock, googleClient := newMockGoogle(t)
	opts.Google = googleClient
	st, handler := newTestServerOpts(t, opts)
	return st, handler, mock
}

// adminClient membuat admin pertama dan mengembalikan klien yang sudah masuk.
func adminClient(t *testing.T, handler http.Handler) *client {
	t.Helper()
	c := newClient(t, handler)
	setupAdmin(t, c)
	return c
}

// saveCredentials menyimpan kredensial OAuth lewat form Pengaturan.
func saveCredentials(t *testing.T, c *client, clientID, clientSecret string) (*http.Response, string) {
	t.Helper()
	resp, body := c.do(http.MethodGet, "/pengaturan", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /pengaturan = %d, mau 200", resp.StatusCode)
	}
	return c.do(http.MethodPost, "/pengaturan/kredensial", url.Values{
		"csrf_token":    {csrfFrom(t, body)},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
	})
}

func mustSaveCredentials(t *testing.T, c *client) {
	t.Helper()
	resp, _ := saveCredentials(t, c, testClientID, testClientSecret)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("simpan kredensial = %d, mau 303", resp.StatusCode)
	}
}

// startLink memulai penautan dan mengembalikan state dari URL Google.
func startLink(t *testing.T, c *client, path string) (state string, authURL *url.URL) {
	t.Helper()
	page := "/channel"
	_, body := c.do(http.MethodGet, page, nil)
	resp, _ := c.do(http.MethodPost, path, url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST %s = %d, mau 303 ke Google", path, resp.StatusCode)
	}
	authURL, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state = authURL.Query().Get("state")
	if state == "" {
		t.Fatalf("URL otorisasi tanpa state: %s", authURL)
	}
	return state, authURL
}

func callback(t *testing.T, c *client, query url.Values) (*http.Response, string) {
	t.Helper()
	return c.do(http.MethodGet, "/oauth/callback?"+query.Encode(), nil)
}

// linkChannel menjalankan alur tautkan channel sampai selesai.
func linkChannel(t *testing.T, c *client) {
	t.Helper()
	state, _ := startLink(t, c, "/channel/tautkan")
	resp, _ := callback(t, c, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/channel") {
		t.Fatalf("callback channel = %d ke %q, mau 303 ke /channel",
			resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestKredensialTerenkripsiSecretTidakTampil(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)

	// Secret kosong pada pengisian pertama ditolak.
	resp, _ := saveCredentials(t, admin, testClientID, "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("kredensial tanpa secret pertama kali = %d, mau 400", resp.StatusCode)
	}

	mustSaveCredentials(t, admin)

	// Di database hanya ciphertext, bukan plaintext secret.
	creds, err := st.GoogleCredentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if creds.ClientSecretEnc == testClientSecret || strings.Contains(creds.ClientSecretEnc, testClientSecret) {
		t.Error("Client Secret tersimpan plaintext di database")
	}
	box := secretbox.New([]byte(testSecret))
	plain, err := box.Decrypt(secretbox.ContextGoogleClientSecret, creds.ClientSecretEnc)
	if err != nil || plain != testClientSecret {
		t.Errorf("dekripsi secret tersimpan = %q, %v", plain, err)
	}

	// Halaman Pengaturan: Client ID + Redirect URI + nilai Branding
	// tampil, secret tidak pernah tampil balik.
	resp, body := admin.do(http.MethodGet, "/pengaturan", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /pengaturan = %d", resp.StatusCode)
	}
	for _, want := range []string{
		testClientID,
		"http://example.com/oauth/callback",
		"Terpasang",
		"https://awanplod.awanservers.com/about",
		"https://awanplod.awanservers.com/privacy",
		"https://awanplod.awanservers.com/terms",
		"awanservers.com",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("halaman Pengaturan tidak mengandung %q", want)
		}
	}
	if strings.Contains(body, testClientSecret) {
		t.Error("Client Secret tampil balik di HTML Pengaturan")
	}
	// Tombol Tautkan adalah POST yang di-redirect ke Google: CSP
	// form-action harus mengizinkan accounts.google.com.
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://accounts.google.com") {
		t.Errorf("CSP form-action tidak mengizinkan redirect OAuth Google: %q", csp)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /pengaturan Cache-Control = %q, mau no-store", got)
	}

	// Edit dengan secret kosong mempertahankan secret lama.
	resp, _ = saveCredentials(t, admin, testClientID, "")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit kredensial secret kosong = %d, mau 303", resp.StatusCode)
	}
	creds, _ = st.GoogleCredentials(context.Background())
	plain, err = box.Decrypt(secretbox.ContextGoogleClientSecret, creds.ClientSecretEnc)
	if err != nil || plain != testClientSecret {
		t.Errorf("secret lama tidak dipertahankan: %q, %v", plain, err)
	}

	// Edit dengan secret baru mengganti yang tersimpan.
	resp, _ = saveCredentials(t, admin, testClientID, "GOCSPX-secret-baru-456")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit kredensial secret baru = %d, mau 303", resp.StatusCode)
	}
	creds, _ = st.GoogleCredentials(context.Background())
	plain, _ = box.Decrypt(secretbox.ContextGoogleClientSecret, creds.ClientSecretEnc)
	if plain != "GOCSPX-secret-baru-456" {
		t.Errorf("secret baru tidak tersimpan: %q", plain)
	}
}

func TestTautkanChannelSukses(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	state, authURL := startLink(t, admin, "/channel/tautkan")
	q := authURL.Query()
	if q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
		t.Errorf("URL otorisasi harus offline+consent: %s", authURL)
	}
	if q.Get("redirect_uri") != "http://example.com/oauth/callback" {
		t.Errorf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	for _, scope := range []string{"youtube.upload", "youtube.force-ssl", "youtube.readonly"} {
		if !strings.Contains(q.Get("scope"), scope) {
			t.Errorf("scope %q tidak mengandung %s", q.Get("scope"), scope)
		}
	}
	if strings.Contains(authURL.String(), testClientSecret) || strings.Contains(authURL.String(), testRefreshToken) {
		t.Error("secret/token bocor ke URL otorisasi")
	}

	resp, _ := callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback = %d, mau 303", resp.StatusCode)
	}

	// Tukar code memakai redirect_uri yang sama persis + secret di body.
	mock.mu.Lock()
	forms := mock.exchangeForms
	mock.mu.Unlock()
	if len(forms) != 1 || forms[0].Get("redirect_uri") != "http://example.com/oauth/callback" ||
		forms[0].Get("client_secret") != testClientSecret {
		t.Errorf("form tukar code salah: %v", forms)
	}

	channels, err := st.ListChannels(context.Background())
	if err != nil || len(channels) != 1 {
		t.Fatalf("channel tersimpan = %v, %v", channels, err)
	}
	ch := channels[0]
	if ch.YouTubeChannelID != "UC123" || ch.Title != "Channel Satu" || ch.Status != store.StatusConnected {
		t.Errorf("channel = %+v", ch)
	}
	if strings.Contains(ch.RefreshTokenEnc, testRefreshToken) {
		t.Error("refresh token tersimpan plaintext di database")
	}
	box := secretbox.New([]byte(testSecret))
	plain, err := box.Decrypt(secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc)
	if err != nil || plain != testRefreshToken {
		t.Errorf("dekripsi refresh token = %q, %v", plain, err)
	}

	resp, body := admin.do(http.MethodGet, "/channel", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Channel Satu") ||
		!strings.Contains(body, "Terhubung") {
		t.Errorf("halaman channel = %d, harus menampilkan channel terhubung", resp.StatusCode)
	}
	if strings.Contains(body, testRefreshToken) || strings.Contains(body, testClientSecret) {
		t.Error("token/secret tampil di halaman channel")
	}
}

// Menu/route tautkan Drive dan API key Drive sudah dihapus tuntas:
// route lama 404 (bukan disembunyikan), nav tidak memuat Drive, dan
// Pengaturan tidak memuat tab/form API Key.
func TestRouteDriveLama404DanTanpaAPIKeyPengaturan(t *testing.T) {
	_, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	for _, path := range []string{"/drive", "/drive/tautkan", "/drive/1/cek", "/drive/1/putus"} {
		resp, _ := admin.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, mau 404 (route Drive lama dihapus)", path, resp.StatusCode)
		}
	}
	_, home := admin.do(http.MethodGet, "/", nil)
	if strings.Contains(home, `href="/drive"`) {
		t.Error("nav masih memuat menu Drive")
	}
	// POST route lama juga 404 sesudah CSRF sah.
	_, body := admin.do(http.MethodGet, "/pengaturan", nil)
	resp, _ := admin.do(http.MethodPost, "/drive/tautkan", url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST /drive/tautkan = %d, mau 404", resp.StatusCode)
	}

	// Route API key lama 404 walau CSRF sah, dan Pengaturan tidak
	// memuat tab/form API Key lagi.
	_, body = admin.do(http.MethodGet, "/pengaturan", nil)
	resp, _ = admin.do(http.MethodPost, "/pengaturan/api-key", url.Values{
		"csrf_token": {csrfFrom(t, body)},
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST /pengaturan/api-key = %d, mau 404", resp.StatusCode)
	}
	if strings.Contains(body, "API Key") || strings.Contains(body, "api-key") {
		t.Error("halaman Pengaturan masih memuat API Key")
	}
}

// Akun Google yang mengelola >1 channel ditolak bersih (1 akun
// AwanPlod = 1 channel, tidak menebak). Memutus satu channel tidak
// mencabut token di Google selama channel lain (pemilik berbeda)
// masih memakai refresh token yang sama.
func TestChannelBrandBanyakDitolakDanPutusTidakRevokeBersama(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	ctx := context.Background()
	mock.mu.Lock()
	mock.channels = []googleapi.Channel{
		{ID: "UC123", Title: "Channel Satu"},
		{ID: "UC456", Title: "Channel Dua"},
	}
	mock.mu.Unlock()
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	state, _ := startLink(t, admin, "/channel/tautkan")
	resp, body := callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "satu akun AwanPlod terikat tepat satu channel") {
		t.Fatalf("callback brand banyak = %d, mau 400 jelas:\n%s", resp.StatusCode, body)
	}
	if channels, _ := st.ListChannels(ctx); len(channels) != 0 {
		t.Fatalf("brand banyak tidak boleh menyimpan channel, ada %d", len(channels))
	}

	// Dua channel pemilik berbeda berbagi refresh token yang sama
	// (mis. ditautkan dari akun Google yang sama untuk dua akun).
	adminUser, err := st.UserByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("kata-sandi-operator")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := st.CreateUser(ctx, "operator", hash, store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	box := secretbox.New([]byte(testSecret))
	enc, err := box.Encrypt(secretbox.ContextChannelRefreshToken, testRefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	ch1, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", enc, adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	ch2, err := st.UpsertChannel(ctx, "UC456", "Channel Dua", "", enc, operator.ID)
	if err != nil {
		t.Fatal(err)
	}
	disconnect := func(id int64) {
		t.Helper()
		_, body := admin.do(http.MethodGet, "/channel", nil)
		resp, _ := admin.do(http.MethodPost, fmt.Sprintf("/channel/%d/putus", id),
			url.Values{"csrf_token": {csrfFrom(t, body)}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("putus channel %d = %d, mau 303", id, resp.StatusCode)
		}
	}
	disconnect(ch1.ID)
	if got := mock.revoked(); len(got) != 0 {
		t.Errorf("revoke dipanggil padahal token masih dipakai channel lain: %v", got)
	}
	disconnect(ch2.ID)
	if got := mock.revoked(); len(got) != 1 || got[0] != testRefreshToken {
		t.Errorf("revoke sesudah channel terakhir putus = %v, mau [refresh token]", got)
	}
}

func TestStateMismatchReuseExpiredDanSesiLainDitolak(t *testing.T) {
	now := time.Now()
	st, handler, _ := newGoogleTestServer(t, web.Options{Now: func() time.Time { return now }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	// State palsu.
	resp, _ := callback(t, admin, url.Values{"code": {"code-1"}, "state": {"state-palsu"}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback state palsu = %d, mau 400", resp.StatusCode)
	}

	// State kedaluwarsa.
	state, _ := startLink(t, admin, "/channel/tautkan")
	now = now.Add(11 * time.Minute)
	resp, body := callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "kedaluwarsa") {
		t.Errorf("callback state kedaluwarsa = %d, mau 400 kedaluwarsa", resp.StatusCode)
	}
	now = time.Now()

	// State dari sesi lain (admin sama, sesi browser berbeda).
	state, _ = startLink(t, admin, "/channel/tautkan")
	other := newClient(t, handler)
	if resp := login(t, other, adminUser, adminPassword); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login sesi kedua = %d", resp.StatusCode)
	}
	resp, _ = callback(t, other, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback state sesi lain = %d, mau 400", resp.StatusCode)
	}

	// State sah sekali pakai: sukses pertama, replay ditolak.
	state, _ = startLink(t, admin, "/channel/tautkan")
	resp, _ = callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback sah = %d, mau 303", resp.StatusCode)
	}
	resp, _ = callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback replay state = %d, mau 400", resp.StatusCode)
	}

	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 1 {
		t.Errorf("channel tersimpan = %d, mau tepat 1 (percobaan gagal tidak menyimpan)", len(channels))
	}
}

func TestCallbackAccessDenied(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	state, _ := startLink(t, admin, "/channel/tautkan")
	resp, body := callback(t, admin, url.Values{"error": {"access_denied"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "dibatalkan") {
		t.Errorf("callback access_denied = %d, mau 400 dibatalkan", resp.StatusCode)
	}
	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 0 {
		t.Errorf("access_denied tidak boleh menyimpan channel, ada %d", len(channels))
	}
}

func TestRefreshTokenTidakDiberikanErrorJelas(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	mock.mu.Lock()
	mock.refreshToken = ""
	mock.mu.Unlock()
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	state, _ := startLink(t, admin, "/channel/tautkan")
	resp, body := callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("callback tanpa refresh token = %d, mau 502", resp.StatusCode)
	}
	if !strings.Contains(body, "tidak memberikan refresh token") ||
		!strings.Contains(body, "tautkan ulang") {
		t.Errorf("pesan tanpa refresh token tidak jelas:\n%s", body)
	}
	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 0 {
		t.Errorf("tanpa refresh token tidak boleh ada channel tersimpan, ada %d", len(channels))
	}
}

func TestTautkanTanpaKredensial(t *testing.T) {
	_, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)

	_, body := admin.do(http.MethodGet, "/channel", nil)
	if !strings.Contains(body, "Client ID/Secret") {
		t.Error("halaman channel tanpa kredensial harus memperingatkan isi kredensial dulu")
	}
	resp, _ := admin.do(http.MethodPost, "/channel/tautkan",
		url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/pengaturan") {
		t.Errorf("tautkan tanpa kredensial = %d ke %q, mau 303 ke /pengaturan",
			resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestPutusChannelHapusTokenDanRevoke(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	linkChannel(t, admin)

	channels, _ := st.ListChannels(context.Background())
	_, body := admin.do(http.MethodGet, "/channel", nil)
	resp, _ := admin.do(http.MethodPost, fmt.Sprintf("/channel/%d/putus", channels[0].ID),
		url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("putus channel = %d, mau 303", resp.StatusCode)
	}
	channels, _ = st.ListChannels(context.Background())
	if len(channels) != 0 {
		t.Errorf("channel sesudah putus = %d, mau 0 (token lokal terhapus)", len(channels))
	}
	if got := mock.revoked(); len(got) != 1 || got[0] != testRefreshToken {
		t.Errorf("revoke ke Google = %v, mau [refresh token]", got)
	}
}

func TestStatusInvalidGrantPerluTautkanUlang(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	linkChannel(t, admin)

	mock.mu.Lock()
	mock.refreshError = "invalid_grant"
	mock.mu.Unlock()

	check := func(page, path string) string {
		t.Helper()
		_, body := admin.do(http.MethodGet, page, nil)
		resp, _ := admin.do(http.MethodPost, path, url.Values{"csrf_token": {csrfFrom(t, body)}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("POST %s = %d, mau 303", path, resp.StatusCode)
		}
		_, body = admin.do(http.MethodGet, page, nil)
		return body
	}

	channels, _ := st.ListChannels(context.Background())
	body := check("/channel", fmt.Sprintf("/channel/%d/cek", channels[0].ID))
	if !strings.Contains(body, "Perlu tautkan ulang") {
		t.Errorf("halaman channel sesudah invalid_grant harus menampilkan perlu tautkan ulang:\n%s", body)
	}
	channels, _ = st.ListChannels(context.Background())
	if channels[0].Status != store.StatusNeedsRelink || channels[0].LastError == "" ||
		channels[0].LastCheckedAt.IsZero() {
		t.Errorf("status channel sesudah invalid_grant = %+v", channels[0])
	}
	if strings.Contains(channels[0].LastError, "detail mentah") {
		t.Error("last_error mengandung deskripsi mentah Google")
	}

	// Izin pulih: cek ulang mengembalikan status terhubung.
	mock.mu.Lock()
	mock.refreshError = ""
	mock.mu.Unlock()
	body = check("/channel", fmt.Sprintf("/channel/%d/cek", channels[0].ID))
	if !strings.Contains(body, "Terhubung") || strings.Contains(body, "Perlu tautkan ulang") {
		t.Error("cek ulang sesudah pulih harus kembali Terhubung")
	}
}

func TestGantiClientIDTandaiPerluTautkanUlang(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	linkChannel(t, admin)

	resp, _ := saveCredentials(t, admin, "999-client-baru.apps.googleusercontent.com", "")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ganti client ID = %d, mau 303", resp.StatusCode)
	}
	channels, _ := st.ListChannels(context.Background())
	if channels[0].Status != store.StatusNeedsRelink {
		t.Errorf("sesudah ganti Client ID: channel=%q, mau perlu_taut_ulang", channels[0].Status)
	}
}

// RBAC: pengguna boleh halaman Channel/Log miliknya dan menautkan
// channel sendiri, tetapi Pengaturan/Menu Pengguna/kredensial dan
// putus channel khusus admin (403), dan channel orang lain 404.
func TestPenggunaTidakBisaPengaturanPenggunaDanPutus(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	linkChannel(t, admin)
	channels, _ := st.ListChannels(context.Background())

	hash, err := auth.HashPassword("kata-sandi-operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(context.Background(), "operator", hash, store.RoleOperator); err != nil {
		t.Fatal(err)
	}
	operator := newClient(t, handler)
	if resp := login(t, operator, "operator", "kata-sandi-operator"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login operator = %d", resp.StatusCode)
	}

	_, home := operator.do(http.MethodGet, "/", nil)
	for _, link := range []string{`href="/pengaturan"`, `href="/pengguna"`} {
		if strings.Contains(home, link) {
			t.Errorf("menu %s tidak boleh tampil untuk pengguna", link)
		}
	}
	for _, link := range []string{`href="/channel"`, `href="/log"`} {
		if !strings.Contains(home, link) {
			t.Errorf("menu %s harus tampil untuk pengguna", link)
		}
	}
	csrf := csrfFrom(t, home)

	for _, path := range []string{"/pengaturan", "/pengguna"} {
		resp, _ := operator.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("pengguna GET %s = %d, mau 403", path, resp.StatusCode)
		}
	}
	for _, path := range []string{"/channel", "/log"} {
		resp, _ := operator.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("pengguna GET %s = %d, mau 200", path, resp.StatusCode)
		}
	}
	for _, path := range []string{
		"/pengaturan/kredensial", "/pengguna",
		fmt.Sprintf("/channel/%d/putus", channels[0].ID),
	} {
		resp, _ := operator.do(http.MethodPost, path, url.Values{"csrf_token": {csrf}})
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("pengguna POST %s = %d, mau 403", path, resp.StatusCode)
		}
	}
	// Cek channel milik admin: 404, bukan 403 (tidak membocorkan).
	resp, _ := operator.do(http.MethodPost,
		fmt.Sprintf("/channel/%d/cek", channels[0].ID), url.Values{"csrf_token": {csrf}})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("pengguna cek channel orang lain = %d, mau 404", resp.StatusCode)
	}

	channels, _ = st.ListChannels(context.Background())
	if len(channels) != 1 {
		t.Errorf("tautan berubah oleh pengguna: channel=%d", len(channels))
	}
}

// Halaman publik milik AwanPlod sendiri untuk Branding project Google
// Cloud-nya: tidak menyebut aplikasi lain, dan /privacy eksplisit soal
// data Google yang diakses.
func TestHalamanPublikMilikAwanPlod(t *testing.T) {
	_, handler := newTestServer(t)
	c := newClient(t, handler)

	bodies := map[string]string{}
	for _, path := range []string{"/about", "/privacy", "/terms"} {
		resp, body := c.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, mau 200", path, resp.StatusCode)
		}
		bodies[path] = body
		if strings.Contains(body, "AwanStream") {
			t.Errorf("halaman publik %s menyebut AwanStream; harus milik AwanPlod sendiri", path)
		}
		if !strings.Contains(body, "AwanPlod") {
			t.Errorf("halaman publik %s tidak menyebut AwanPlod", path)
		}
	}

	privacy := bodies["/privacy"]
	for _, want := range []string{
		"YouTube", "mengunggah video terjadwal", "thumbnail", "identitas channel",
		"Google Drive", "link berbagi", "siapa saja yang memiliki link",
		"tidak menautkan akun Google Drive",
	} {
		if !strings.Contains(privacy, want) {
			t.Errorf("/privacy tidak menyebut akses Google %q", want)
		}
	}
	if strings.Contains(privacy, "drive.readonly") || strings.Contains(privacy, "readonly") {
		t.Error("/privacy masih menyebut scope Drive readonly")
	}
}

// Granular consent sebagian pada penautan channel (mis. hanya
// youtube.readonly disetujui) wajib ditolak sebelum menyimpan apa pun:
// channel seperti itu tampak Terhubung tetapi upload/thumbnail gagal.
func TestScopeSebagianChannelDitolakTidakTersimpan(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	mock.mu.Lock()
	mock.exchangeScope = scopePtr("https://www.googleapis.com/auth/youtube.readonly")
	mock.mu.Unlock()

	state, _ := startLink(t, admin, "/channel/tautkan")
	resp, body := callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback scope sebagian = %d, mau 400", resp.StatusCode)
	}
	if !strings.Contains(body, "setujui semua izin") || !strings.Contains(body, "Tidak ada tautan yang disimpan") {
		t.Errorf("pesan scope sebagian tidak jelas:\n%s", body)
	}
	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 0 {
		t.Fatalf("scope sebagian tidak boleh menyimpan channel, ada %d", len(channels))
	}

	// Tautan lama yang perlu tautkan ulang juga tidak boleh tertimpa
	// percobaan tautkan ulang berscope sebagian.
	mock.mu.Lock()
	mock.exchangeScope = nil
	mock.mu.Unlock()
	linkChannel(t, admin)
	linked, _ := st.ListChannels(context.Background())
	if err := st.UpdateChannelStatus(context.Background(), linked[0].ID,
		store.StatusNeedsRelink, "izin mati"); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	mock.exchangeScope = scopePtr("https://www.googleapis.com/auth/youtube.upload https://www.googleapis.com/auth/youtube.readonly")
	mock.refreshToken = "1//refresh-token-sebagian"
	mock.mu.Unlock()
	state, _ = startLink(t, admin, "/channel/tautkan")
	resp, _ = callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("tautkan ulang scope sebagian = %d, mau 400", resp.StatusCode)
	}
	channels, _ = st.ListChannels(context.Background())
	if len(channels) != 1 || channels[0].Status != store.StatusNeedsRelink {
		t.Fatalf("tautan lama berubah oleh scope sebagian: %+v", channels)
	}
	box := secretbox.New([]byte(testSecret))
	plain, err := box.Decrypt(secretbox.ContextChannelRefreshToken, channels[0].RefreshTokenEnc)
	if err != nil || plain != testRefreshToken {
		t.Errorf("refresh token lama tertimpa: %q, %v", plain, err)
	}
}

// Field scope absen di respons token berarti sama persis dengan yang
// diminta (RFC 6749): penautan diterima, bukan ditolak.
func TestScopeAbsenDiterima(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	mock.mu.Lock()
	if mock.exchangeScope != nil || mock.refreshScope != nil {
		t.Fatal("mock bawaan harus tanpa field scope")
	}
	mock.mu.Unlock()
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	linkChannel(t, admin)

	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 1 || channels[0].Status != store.StatusConnected {
		t.Errorf("channel scope absen = %+v, mau 1 terhubung", channels)
	}
}

// Scope penuh yang diberikan Google (boleh ada scope ekstra) diterima.
func TestScopePenuhDiterima(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	mock.mu.Lock()
	mock.exchangeScope = scopePtr(strings.Join(googleapi.ChannelScopes, " ") + " openid")
	mock.mu.Unlock()
	linkChannel(t, admin)

	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 1 || channels[0].Status != store.StatusConnected {
		t.Errorf("channel scope penuh = %+v, mau 1 terhubung", channels)
	}
}

// Izin menyusut sesudah tertaut (respons refresh berscope sebagian)
// membuat cek ulang menandai perlu tautkan ulang, bukan Terhubung.
func TestCekUlangScopeMenyusutPerluTautkanUlang(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	linkChannel(t, admin)

	mock.mu.Lock()
	mock.refreshScope = scopePtr("https://www.googleapis.com/auth/youtube.readonly")
	mock.mu.Unlock()

	check := func(page, path string) string {
		t.Helper()
		_, body := admin.do(http.MethodGet, page, nil)
		resp, _ := admin.do(http.MethodPost, path, url.Values{"csrf_token": {csrfFrom(t, body)}})
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("POST %s = %d, mau 303", path, resp.StatusCode)
		}
		_, body = admin.do(http.MethodGet, page, nil)
		return body
	}

	channels, _ := st.ListChannels(context.Background())
	body := check("/channel", fmt.Sprintf("/channel/%d/cek", channels[0].ID))
	if !strings.Contains(body, "Perlu tautkan ulang") {
		t.Errorf("halaman channel sesudah scope menyusut harus perlu tautkan ulang:\n%s", body)
	}
	channels, _ = st.ListChannels(context.Background())
	if channels[0].Status != store.StatusNeedsRelink ||
		!strings.Contains(channels[0].LastError, "setujui semua izin") {
		t.Errorf("status channel sesudah scope menyusut = %+v", channels[0])
	}

	// Scope pulih penuh: cek ulang kembali Terhubung.
	mock.mu.Lock()
	mock.refreshScope = scopePtr(strings.Join(googleapi.ChannelScopes, " "))
	mock.mu.Unlock()
	body = check("/channel", fmt.Sprintf("/channel/%d/cek", channels[0].ID))
	if !strings.Contains(body, "Terhubung") || strings.Contains(body, "Perlu tautkan ulang") {
		t.Error("cek ulang sesudah scope pulih harus kembali Terhubung")
	}
}

// Refresh yang mengembalikan refresh_token baru (rotasi) menyimpan token
// baru terenkripsi ke semua baris yang memakai token lama yang sama
// (dua channel pemilik berbeda dari akun Google yang sama).
func TestRotasiRefreshTokenTersimpanKeBarisTerkait(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	ctx := context.Background()
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	adminUser, err := st.UserByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword("kata-sandi-operator")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := st.CreateUser(ctx, "operator", hash, store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	box := secretbox.New([]byte(testSecret))
	enc, err := box.Encrypt(secretbox.ContextChannelRefreshToken, testRefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", enc, adminUser.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChannel(ctx, "UC456", "Channel Dua", "", enc, operator.ID); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	mock.channels = []googleapi.Channel{
		{ID: "UC123", Title: "Channel Satu"},
		{ID: "UC456", Title: "Channel Dua"},
	}
	const rotated = "1//refresh-token-rotasi-baru"
	mock.rotatedRefreshToken = rotated
	mock.mu.Unlock()

	channels, _ := st.ListChannels(ctx)
	_, body := admin.do(http.MethodGet, "/channel", nil)
	resp, _ := admin.do(http.MethodPost, fmt.Sprintf("/channel/%d/cek", channels[0].ID),
		url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cek channel rotasi = %d, mau 303", resp.StatusCode)
	}

	channels, _ = st.ListChannels(ctx)
	if len(channels) != 2 {
		t.Fatalf("channel = %d, mau 2", len(channels))
	}
	for _, ch := range channels {
		if strings.Contains(ch.RefreshTokenEnc, rotated) {
			t.Error("refresh token rotasi tersimpan plaintext")
		}
		plain, err := box.Decrypt(secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc)
		if err != nil || plain != rotated {
			t.Errorf("channel %s token sesudah rotasi = %q, %v; mau token baru", ch.YouTubeChannelID, plain, err)
		}
		if ch.Status != store.StatusConnected {
			t.Errorf("channel %s status = %q, mau terhubung", ch.YouTubeChannelID, ch.Status)
		}
	}
}

// TestOriginPublikDipinUntukRedirectURI (Task 6, known-issues Task 2):
// dengan AWANPLOD_PUBLIC_ORIGIN terisi, Redirect URI yang ditampilkan
// panel mengikuti origin pin, bukan Host request — Host asing di
// belakang reverse proxy tidak bisa menggesernya.
func TestOriginPublikDipinUntukRedirectURI(t *testing.T) {
	_, handler := newTestServerOpts(t, web.Options{
		PublicOrigin: "https://awanplod.awanservers.com",
	})
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	// URL absolut membuat httptest memasang Host asing.
	resp, body := admin.do(http.MethodGet, "http://host-asing.example/pengaturan", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /pengaturan Host asing = %d, mau 200", resp.StatusCode)
	}
	if !strings.Contains(body, "https://awanplod.awanservers.com/oauth/callback") {
		t.Error("Redirect URI tidak memakai origin publik yang dipin")
	}
	if strings.Contains(body, "host-asing.example/oauth/callback") {
		t.Error("Redirect URI mengikuti Host request padahal origin dipin")
	}
}

// Handle + link publik di menu Channel: sesudah tautkan handle tampil
// sebagai link; channel lama tanpa handle menampilkan link berbasis
// ID, lalu Cek Ulang mengisi handle-nya.
func TestHandleChannelTampilDanTerisiSaatCekUlang(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)

	// Channel lama: tertaut sebelum fitur handle, handle kosong.
	mock.mu.Lock()
	mock.channels = []googleapi.Channel{{ID: "UC123", Title: "Channel Satu"}}
	mock.mu.Unlock()
	linkChannel(t, admin)
	_, body := admin.do(http.MethodGet, "/channel", nil)
	if !strings.Contains(body, `href="https://www.youtube.com/channel/UC123"`) {
		t.Errorf("channel tanpa handle harus menampilkan link publik berbasis ID:\n%s", body)
	}
	channels, _ := st.ListChannels(context.Background())
	if len(channels) != 1 || channels[0].Handle != "" {
		t.Fatalf("channel lama = %+v, mau handle kosong", channels)
	}

	// Google kini mengembalikan customUrl; Cek Ulang mengisi handle.
	mock.mu.Lock()
	mock.channels = []googleapi.Channel{{ID: "UC123", Title: "Channel Satu", Handle: "ChannelSatu"}}
	mock.mu.Unlock()
	resp, _ := admin.do(http.MethodPost, fmt.Sprintf("/channel/%d/cek", channels[0].ID),
		url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cek ulang = %d, mau 303", resp.StatusCode)
	}
	channels, _ = st.ListChannels(context.Background())
	if channels[0].Handle != "ChannelSatu" {
		t.Errorf("handle sesudah cek ulang = %q, mau ChannelSatu", channels[0].Handle)
	}
	_, body = admin.do(http.MethodGet, "/channel", nil)
	if !strings.Contains(body, `href="https://www.youtube.com/@ChannelSatu" target="_blank" rel="noopener">@ChannelSatu</a>`) {
		t.Errorf("handle harus tampil sebagai link publik:\n%s", body)
	}
	if !strings.Contains(body, "ID UC123") {
		t.Errorf("ID tetap tampil di samping handle:\n%s", body)
	}
}
