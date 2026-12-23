// Package googleapi adalah klien Google OAuth + YouTube Data API
// seperlunya untuk AwanPlod: URL otorisasi, tukar code, refresh
// access token, identitas channel (channels.list?mine=true), revoke
// token, dan unduhan file Drive lewat link berbagi anyone-with-link
// (drive_share.go, tanpa OAuth akun Drive).
//
// Semua URL dasar bisa diinjeksi lewat Client agar tes memakai httptest
// tanpa kredensial Google asli. Pesan error yang keluar dari paket ini
// sudah bahasa manusia (Indonesia) dan tidak pernah mengandung token,
// Client Secret, atau body respons mentah dari Google.
package googleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Scope OAuth per keperluan penautan.
const (
	ScopeUpload    = "https://www.googleapis.com/auth/youtube.upload"
	ScopeForceSSL  = "https://www.googleapis.com/auth/youtube.force-ssl"
	ScopeReadonly  = "https://www.googleapis.com/auth/youtube.readonly"
	ScopeAnalytics = "https://www.googleapis.com/auth/yt-analytics.readonly"
)

var (
	// ChannelScopes diminta saat menautkan channel: upload, thumbnail
	// (force-ssl), identitas + daftar video (readonly), dan performa
	// per video untuk menu Laporan (yt-analytics.readonly).
	ChannelScopes = []string{ScopeUpload, ScopeForceSSL, ScopeReadonly, ScopeAnalytics}
	// UploadScopes adalah scope wajib jalur upload/cek koneksi.
	// Sengaja tanpa analytics: channel yang ditautkan sebelum menu
	// Laporan ada tokennya belum punya scope analytics, dan tugas
	// upload-nya tidak boleh ikut rusak. Menu Laporan yang meminta
	// tautkan ulang bila analytics ditolak Google.
	UploadScopes = []string{ScopeUpload, ScopeForceSSL, ScopeReadonly}
)

// URL bawaan Google. Tes menggantinya dengan server httptest.
const (
	DefaultAuthURL        = "https://accounts.google.com/o/oauth2/v2/auth"
	DefaultTokenURL       = "https://oauth2.googleapis.com/token"
	DefaultRevokeURL      = "https://oauth2.googleapis.com/revoke"
	DefaultYouTubeBaseURL = "https://www.googleapis.com/youtube/v3"
	// DefaultUploadBaseURL adalah pangkal endpoint upload YouTube
	// (videos.insert resumable + thumbnails.set).
	DefaultUploadBaseURL = "https://www.googleapis.com/upload/youtube/v3"
	// DefaultAnalyticsBaseURL adalah pangkal YouTube Analytics API v2
	// (reports.query performa per video, menu Laporan).
	DefaultAnalyticsBaseURL = "https://youtubeanalytics.googleapis.com/v2"
	// DefaultReportingBaseURL adalah pangkal YouTube Reporting API v1
	// (laporan harian CSV impressions/CTR, menu Laporan). API ini
	// harus di-enable tersendiri di Google Cloud, scope sama dengan
	// Analytics (yt-analytics.readonly).
	DefaultReportingBaseURL = "https://youtubereporting.googleapis.com/v1"
)

// maxResponseBytes membatasi body respons Google yang dibaca. Respons
// token/identitas kecil; batas ini menolak body raksasa tak terduga.
const maxResponseBytes = 1 << 20

// Client adalah klien Google API. Field URL kosong berarti memakai
// URL bawaan Google.
type Client struct {
	HTTPClient     *http.Client
	AuthURL        string
	TokenURL       string
	RevokeURL      string
	YouTubeBaseURL string
	UploadBaseURL  string
	// AnalyticsBaseURL adalah pangkal YouTube Analytics API;
	// kosong berarti bawaan Google.
	AnalyticsBaseURL string
	// ReportingBaseURL adalah pangkal YouTube Reporting API;
	// kosong berarti bawaan Google.
	ReportingBaseURL string
	// DriveUserContentURL adalah endpoint unduhan publik link
	// berbagi; kosong berarti bawaan Google.
	DriveUserContentURL string
}

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) authURL() string {
	if c != nil && c.AuthURL != "" {
		return c.AuthURL
	}
	return DefaultAuthURL
}

func (c *Client) tokenURL() string {
	if c != nil && c.TokenURL != "" {
		return c.TokenURL
	}
	return DefaultTokenURL
}

func (c *Client) revokeURL() string {
	if c != nil && c.RevokeURL != "" {
		return c.RevokeURL
	}
	return DefaultRevokeURL
}

func (c *Client) youtubeBaseURL() string {
	if c != nil && c.YouTubeBaseURL != "" {
		return strings.TrimSuffix(c.YouTubeBaseURL, "/")
	}
	return DefaultYouTubeBaseURL
}

func (c *Client) analyticsBaseURL() string {
	if c != nil && c.AnalyticsBaseURL != "" {
		return strings.TrimSuffix(c.AnalyticsBaseURL, "/")
	}
	return DefaultAnalyticsBaseURL
}

func (c *Client) reportingBaseURL() string {
	if c != nil && c.ReportingBaseURL != "" {
		return strings.TrimSuffix(c.ReportingBaseURL, "/")
	}
	return DefaultReportingBaseURL
}

func (c *Client) uploadBaseURL() string {
	if c != nil && c.UploadBaseURL != "" {
		return strings.TrimSuffix(c.UploadBaseURL, "/")
	}
	return DefaultUploadBaseURL
}

// Error adalah kegagalan dari Google yang sudah dipetakan ke pesan
// bahasa manusia. Code adalah kode error Google (mis. invalid_grant)
// bila ada; Message aman ditampilkan ke admin. RetryAfter adalah
// petunjuk header Retry-After Google (0 bila tidak ada/tidak valid),
// dibatasi maks 24 jam saat diparse; pemanggil yang memutuskan
// seberapa lama benar-benar menunggu.
type Error struct {
	Code       string
	Status     int
	Message    string
	RetryAfter time.Duration
}

func (e *Error) Error() string { return e.Message }

// IsInvalidGrant melaporkan apakah error ini berarti refresh token /
// code sudah tidak berlaku dan akun harus ditautkan ulang.
func IsInvalidGrant(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == "invalid_grant"
}

// IsInsufficientScope melaporkan apakah error ini berarti scope yang
// benar-benar diberikan Google kurang dari yang dibutuhkan (granular
// consent sebagian) dan akun harus ditautkan ulang dengan semua izin.
func IsInsufficientScope(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == "insufficient_scope"
}

// CodeOf mengembalikan kode error Google (atau kode internal paket
// ini) dari err, kosong bila bukan *Error.
func CodeOf(err error) string {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

// StatusOf mengembalikan status HTTP dari err, 0 bila bukan *Error
// atau kegagalan jaringan sebelum respons diterima.
func StatusOf(err error) int {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// RetryAfterOf mengembalikan petunjuk Retry-After dari err (0 bila
// tidak ada). Hanya bermakna untuk error retryable (rate limit/5xx).
func RetryAfterOf(err error) time.Duration {
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.RetryAfter
	}
	return 0
}

// IsQuotaExceeded melaporkan kuota yang habis untuk hari/project ini
// (bukan rate limit sesaat): mengulanginya membabi buta tidak berguna,
// tugas harus ditahan untuk manusia.
func IsQuotaExceeded(err error) bool {
	switch CodeOf(err) {
	case "quotaExceeded", "dailyLimitExceeded", "uploadLimitExceeded":
		return true
	}
	return false
}

// IsRateLimited melaporkan rate limit sesaat; layak retry backoff.
func IsRateLimited(err error) bool {
	switch CodeOf(err) {
	case "rateLimitExceeded", "userRateLimitExceeded":
		return true
	}
	return StatusOf(err) == http.StatusTooManyRequests
}

// IsNotFound melaporkan data tidak ditemukan di Google (file/channel/
// video hilang atau tidak terakses akun tertaut).
func IsNotFound(err error) bool {
	return CodeOf(err) == "notFound" || StatusOf(err) == http.StatusNotFound
}

// IsRetryable melaporkan kegagalan sementara: jaringan putus (tidak
// ada status HTTP), error server Google 5xx, atau rate limit sesaat.
// Error 4xx lain adalah penolakan permanen untuk permintaan itu.
func IsRetryable(err error) bool {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Code {
	case "session_not_found", // ditangani khusus: mulai sesi baru
		"invalid_grant", "insufficient_scope", "invalid_client",
		"unauthorized_client", "quotaExceeded", "dailyLimitExceeded",
		"uploadLimitExceeded", "notFound", "forbidden",
		"insufficientPermissions",
		CodeLinkInaccessible, CodeLinkHTML,
		"drive_range_ignored", "drive_range_mismatch", "drive_short_read",
		"file_too_large", "drive_thumbnail_invalid":
		return false
	case CodeDownloadQuota:
		return true
	}
	if IsRateLimited(err) {
		return true
	}
	return apiErr.Status == 0 || apiErr.Status >= 500
}

// humanMessage memetakan kode error Google ke pesan Indonesia yang
// menjelaskan tindakan berikutnya. Kode tak dikenal menghasilkan pesan
// umum tanpa membocorkan detail respons.
func humanMessage(code string, status int) string {
	switch code {
	case "invalid_grant":
		return "Izin Google sudah tidak berlaku (dicabut atau kedaluwarsa). Tautkan ulang akun ini."
	case "invalid_client", "unauthorized_client":
		return "Client ID/Secret ditolak Google. Periksa kembali kredensial OAuth di Pengaturan."
	case "redirect_uri_mismatch":
		return "Redirect URI tidak cocok dengan yang terdaftar di Google Cloud. Salin Redirect URI dari halaman Pengaturan ke OAuth Client di Google Cloud."
	case "invalid_request":
		return "Permintaan ke Google tidak valid. Coba tautkan ulang; bila berulang, periksa kredensial OAuth di Pengaturan."
	case "access_denied":
		return "Penautan dibatalkan atau izin ditolak di halaman Google."
	case "quotaExceeded", "dailyLimitExceeded", "uploadLimitExceeded":
		return "Kuota upload YouTube untuk project Google ini sudah habis (biasanya pulih keesokan harinya). Tugas ditahan; ulangi sesudah kuota pulih atau periksa kuota di Google Cloud Console."
	case "rateLimitExceeded", "userRateLimitExceeded":
		return "Google membatasi kecepatan permintaan untuk sementara. AwanPlod akan mencoba lagi otomatis."
	case "insufficient_scope":
		return "Izin Google yang disetujui tidak lengkap. Tautkan ulang akun ini dan setujui semua izin yang diminta Google, jangan lewati satu pun."
	case "insufficientPermissions", "forbidden":
		return "Izin Google tidak mencukupi untuk tindakan ini. Tautkan ulang akun dan setujui semua izin yang diminta."
	case "notFound":
		return "Data yang diminta tidak ditemukan di Google (channel/file mungkin sudah dihapus)."
	case "invalidPublishAt", "invalidScheduledPublishTime":
		return "Jadwal tayang ditolak YouTube (mungkin sudah lewat). Edit jadwal ke waktu yang lebih jauh, lalu ulangi."
	case "cannotDownloadFile", "downloadRestriction", "fileNotDownloadable":
		return "File Drive ini tidak boleh diunduh lewat link berbaginya (pemilik membatasi unduhan). Minta pemilik mengizinkan unduhan untuk siapa saja yang memiliki link, lalu ulangi."
	case "invalidVideoMetadata", "invalidTitle", "invalidDescription", "invalidTags", "invalidCategoryId":
		return "Metadata video (judul/deskripsi/tag/kategori) ditolak YouTube. Periksa isian tugas, lalu buat tugas baru bila perlu."
	}
	if status >= 500 {
		return "Google sedang bermasalah (error server). Coba lagi nanti."
	}
	if status != 0 {
		return fmt.Sprintf("Google menolak permintaan (HTTP %d). Coba lagi; bila berulang, tautkan ulang akun.", status)
	}
	return "Tidak bisa menghubungi Google. Periksa koneksi server lalu coba lagi."
}

// AuthCodeURL membangun URL halaman persetujuan Google. access_type
// offline + prompt consent agar Google mengeluarkan refresh token
// setiap penautan, bukan hanya penautan pertama.
func (c *Client) AuthCodeURL(clientID, redirectURI, state string, scopes []string) string {
	q := url.Values{
		"client_id":     {clientID},
		"redirect_uri":  {redirectURI},
		"response_type": {"code"},
		"scope":         {strings.Join(scopes, " ")},
		"state":         {state},
		"access_type":   {"offline"},
		"prompt":        {"consent"},
	}
	return c.authURL() + "?" + q.Encode()
}

// Tokens adalah hasil tukar code / refresh.
type Tokens struct {
	AccessToken  string
	RefreshToken string // kosong pada refresh biasa; Google jarang merotasi
	ExpiresIn    int    // detik
	// Scope adalah daftar scope yang benar-benar diberikan Google
	// (dipisah spasi). ScopePresent membedakan field scope yang absen
	// dari yang ada tetapi kosong/sebagian: menurut RFC 6749 scope
	// absen berarti sama persis dengan yang diminta, sedangkan scope
	// yang ada adalah daftar final hasil granular consent pengguna.
	Scope        string
	ScopePresent bool
}

// MissingScopes mengembalikan scope wajib yang tidak termasuk dalam
// scope yang diberikan Google. Scope absen (ScopePresent false)
// dianggap sama dengan yang diminta sehingga tidak ada yang kurang;
// scope yang ada tetapi kosong berarti tidak ada izin yang diberikan.
func (t Tokens) MissingScopes(required []string) []string {
	if !t.ScopePresent {
		return nil
	}
	granted := make(map[string]bool)
	for _, scope := range strings.Fields(t.Scope) {
		granted[scope] = true
	}
	var missing []string
	for _, scope := range required {
		if !granted[scope] {
			missing = append(missing, scope)
		}
	}
	return missing
}

// CheckScopes memastikan scope yang diberikan Google mencakup semua
// scope wajib tujuan penautan. Kurang satu saja (mis. pengguna hanya
// menyetujui youtube.readonly) menghasilkan error insufficient_scope:
// tautan seperti itu tampak terhubung tetapi upload/thumbnail pasti
// gagal, jadi pemanggil wajib menolak menyimpannya / menandainya
// perlu tautkan ulang.
func (t Tokens) CheckScopes(required []string) error {
	if len(t.MissingScopes(required)) == 0 {
		return nil
	}
	return &Error{Code: "insufficient_scope", Message: humanMessage("insufficient_scope", 0)}
}

type tokenResponse struct {
	AccessToken  string  `json:"access_token"`
	RefreshToken string  `json:"refresh_token"`
	ExpiresIn    int     `json:"expires_in"`
	Scope        *string `json:"scope"` // pointer: absen != ada-tapi-kosong
}

// ExchangeCode menukar authorization code dari callback OAuth menjadi
// access token + refresh token.
func (c *Client) ExchangeCode(ctx context.Context, clientID, clientSecret, code, redirectURI string) (Tokens, error) {
	return c.postToken(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"redirect_uri":  {redirectURI},
	})
}

// RefreshAccessToken menukar refresh token tersimpan menjadi access
// token baru. Dipakai validasi status koneksi dan worker unggahan.
func (c *Client) RefreshAccessToken(ctx context.Context, clientID, clientSecret, refreshToken string) (Tokens, error) {
	return c.postToken(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
		"client_secret": {clientSecret},
	})
}

func (c *Client) postToken(ctx context.Context, form url.Values) (Tokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL(),
		strings.NewReader(form.Encode()))
	if err != nil {
		return Tokens{}, &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		// Error jaringan bisa mengandung URL, tidak mengandung token
		// (token ada di body), tetapi tetap jangan diteruskan mentah.
		return Tokens{}, &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return Tokens{}, &Error{Status: resp.StatusCode, Message: humanMessage("", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return Tokens{}, parseGoogleError(resp.StatusCode, body, resp.Header)
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return Tokens{}, &Error{Status: resp.StatusCode,
			Message: "Respons Google tidak bisa dibaca. Coba lagi nanti."}
	}
	tokens := Tokens{
		AccessToken:  tr.AccessToken,
		RefreshToken: tr.RefreshToken,
		ExpiresIn:    tr.ExpiresIn,
	}
	if tr.Scope != nil {
		tokens.Scope = *tr.Scope
		tokens.ScopePresent = true
	}
	return tokens, nil
}

// parseGoogleError membaca bentuk error OAuth
// ({"error":"invalid_grant",...}) maupun Google API
// ({"error":{"code":403,"errors":[{"reason":"quotaExceeded"}]}}).
// Hanya kode/reason yang diambil; deskripsi mentah tidak diteruskan.
// Header Retry-After (detik atau tanggal HTTP) ikut diparse agar
// pemanggil menghormatinya pada error retryable.
func parseGoogleError(status int, body []byte, header http.Header) *Error {
	retryAfter := parseRetryAfter(header.Get("Retry-After"))
	var oauthErr struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &oauthErr); err == nil && oauthErr.Error != "" {
		return &Error{Code: oauthErr.Error, Status: status, Message: humanMessage(oauthErr.Error, status), RetryAfter: retryAfter}
	}
	var apiErr struct {
		Error struct {
			Code   int    `json:"code"`
			Status string `json:"status"`
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &apiErr); err == nil {
		code := ""
		if len(apiErr.Error.Errors) > 0 {
			code = apiErr.Error.Errors[0].Reason
		}
		if code == "" {
			code = apiErr.Error.Status
		}
		// Status gRPC-style Google API (PERMISSION_DENIED dsb.) dipetakan
		// ke kelompok yang sama dengan reason klasiknya.
		switch code {
		case "PERMISSION_DENIED":
			code = "forbidden"
		case "RESOURCE_EXHAUSTED":
			code = "quotaExceeded"
		case "NOT_FOUND":
			code = "notFound"
		case "UNAUTHENTICATED":
			code = "invalid_grant"
		}
		if code != "" {
			return &Error{Code: code, Status: status, Message: humanMessage(code, status), RetryAfter: retryAfter}
		}
	}
	return &Error{Status: status, Message: humanMessage("", status), RetryAfter: retryAfter}
}

// maxRetryAfter membatasi petunjuk Retry-After yang dipercaya dari
// header: nilai raksasa/malformed tidak boleh memarkir tugas selamanya
// (atau overflow saat dikali time.Second).
const maxRetryAfter = 24 * time.Hour

// parseRetryAfter memarse header Retry-After: jumlah detik atau
// tanggal HTTP. Nilai tidak valid/negatif menghasilkan 0.
func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		if seconds > int64(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		if d := time.Until(when); d > 0 {
			if d > maxRetryAfter {
				return maxRetryAfter
			}
			return d
		}
	}
	return 0
}

// getJSON melakukan GET terautentikasi ke Google API dan mendekode JSON.
func (c *Client) getJSON(ctx context.Context, rawURL, accessToken string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return &Error{Status: resp.StatusCode, Message: humanMessage("", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return parseGoogleError(resp.StatusCode, body, resp.Header)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &Error{Status: resp.StatusCode,
			Message: "Respons Google tidak bisa dibaca. Coba lagi nanti."}
	}
	return nil
}

// Channel adalah identitas satu channel YouTube.
type Channel struct {
	ID    string
	Title string
	// Handle adalah snippet.customUrl tanpa awalan "@"
	// (mis. "FiftyStatesOfRain"); kosong bila channel tidak punya.
	Handle string
}

// normalizeHandle membersihkan customUrl jadi handle tanpa "@".
// Nilai aneh (spasi/garis miring) dibuang agar tidak jadi link rusak.
func normalizeHandle(customURL string) string {
	h := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(customURL), "@"))
	if h == "" || strings.ContainsAny(h, " /\\?#") {
		return ""
	}
	return h
}

// ListMyChannels mengambil channel milik akun yang memberi izin
// (channels.list?mine=true). Akun brand bisa mengembalikan lebih dari
// satu channel; pemanggil memutuskan menyimpannya.
func (c *Client) ListMyChannels(ctx context.Context, accessToken string) ([]Channel, error) {
	q := url.Values{"part": {"snippet"}, "mine": {"true"}}
	var payload struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title     string `json:"title"`
				CustomURL string `json:"customUrl"`
			} `json:"snippet"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, c.youtubeBaseURL()+"/channels?"+q.Encode(), accessToken, &payload); err != nil {
		return nil, err
	}
	channels := make([]Channel, 0, len(payload.Items))
	for _, item := range payload.Items {
		if item.ID == "" {
			continue
		}
		channels = append(channels, Channel{ID: item.ID, Title: item.Snippet.Title, Handle: normalizeHandle(item.Snippet.CustomURL)})
	}
	return channels, nil
}

// Revoke mencabut token di Google (best-effort saat memutus tautan).
// Token dikirim di body form, tidak pernah di URL.
func (c *Client) Revoke(ctx context.Context, token string) error {
	form := url.Values{"token": {token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.revokeURL(),
		strings.NewReader(form.Encode()))
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode != http.StatusOK {
		return parseGoogleError(resp.StatusCode, body, resp.Header)
	}
	return nil
}
