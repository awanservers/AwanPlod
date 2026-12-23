package googleapi

// Klien streaming Drive → YouTube untuk worker (Task 4):
//
//   - metadata + unduh rentang byte file Drive link berbagi ada di
//     drive_share.go (endpoint publik usercontent),
//   - sesi resumable videos.insert (private + publishAt,
//     notifySubscribers=false) lalu PUT per chunk,
//   - tanya offset sesi sesudah putus (PUT kosong Content-Range */size),
//   - thumbnails.set, dan videos.update untuk sinkron jadwal.
//
// File video tidak pernah dibaca utuh ke memori/disk di paket ini:
// pemanggil menyediakan buffer satu chunk. Error yang keluar tetap
// bahasa manusia dan tidak mengandung token, URI sesi upload, atau
// body respons mentah — error jaringan Go (yang memuat URL, termasuk
// URI sesi) tidak pernah diteruskan apa adanya.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// parseContentRange memarse "bytes <start>-<end>/<total|*>" (header
// Content-Range Drive) maupun "bytes=<start>-<end>" (header Range
// respons 308 sesi resumable YouTube, tanpa total).
func parseContentRange(raw string) (start, end, total int64, ok bool) {
	raw = strings.TrimSpace(raw)
	rest, found := strings.CutPrefix(raw, "bytes ")
	if !found {
		rest, found = strings.CutPrefix(raw, "bytes=")
	}
	if !found {
		return 0, 0, 0, false
	}
	if !strings.Contains(rest, "/") {
		rest += "/*"
	}
	rangePart, totalPart, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	startPart, endPart, found := strings.Cut(rangePart, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err error
	if start, err = strconv.ParseInt(startPart, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if end, err = strconv.ParseInt(endPart, 10, 64); err != nil {
		return 0, 0, 0, false
	}
	if totalPart != "*" {
		if total, err = strconv.ParseInt(totalPart, 10, 64); err != nil {
			return 0, 0, 0, false
		}
	}
	return start, end, total, true
}

// VideoMetadata adalah metadata videos.insert. Privacy tidak ada di
// sini: selalu private + PublishAt (terjadwal), tidak bisa dipilih.
type VideoMetadata struct {
	Title             string
	Description       string
	Tags              []string
	CategoryID        string
	PublishAt         time.Time
	MadeForKids       bool
	ContainsSynthetic bool
}

func videoStatusJSON(publishAt time.Time, madeForKids, containsSynthetic bool) map[string]any {
	return map[string]any{
		"privacyStatus":           "private",
		"publishAt":               publishAt.UTC().Format(time.RFC3339),
		"selfDeclaredMadeForKids": madeForKids,
		"containsSyntheticMedia":  containsSynthetic,
	}
}

// StartResumableUpload membuka sesi resumable videos.insert dan
// mengembalikan URI sesi dari header Location. URI itu kredensial
// kemampuan: simpan terenkripsi, jangan tampilkan/log.
func (c *Client) StartResumableUpload(ctx context.Context, accessToken string, meta VideoMetadata, size int64, mimeType string) (string, error) {
	tags := meta.Tags
	if tags == nil {
		tags = []string{}
	}
	payload := map[string]any{
		"snippet": map[string]any{
			"title":       meta.Title,
			"description": meta.Description,
			"tags":        tags,
			"categoryId":  meta.CategoryID,
		},
		"status": videoStatusJSON(meta.PublishAt, meta.MadeForKids, meta.ContainsSynthetic),
		// Channel user tidak pernah memuat promosi berbayar; deklarasi
		// eksplisit false wajib sejak 2026-11-16 (kosong = belum
		// dideklarasikan, bukan "tidak ada").
		"paidProductPlacementDetails": map[string]any{
			"hasPaidProductPlacement": false,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", &Error{Message: humanMessage("", 0)}
	}
	q := url.Values{
		"uploadType":        {"resumable"},
		"part":              {"snippet,status,paidProductPlacementDetails"},
		"notifySubscribers": {"false"},
	}
	rawURL := c.uploadBaseURL() + "/videos?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return "", &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Length", strconv.FormatInt(size, 10))
	req.Header.Set("X-Upload-Content-Type", mimeType)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", parseGoogleError(resp.StatusCode, respBody, resp.Header)
	}
	sessionURI := resp.Header.Get("Location")
	if sessionURI == "" || !validSessionURI(sessionURI) {
		return "", &Error{Code: "session_missing", Status: resp.StatusCode,
			Message: "Google tidak memberikan sesi upload. AwanPlod akan mencoba lagi otomatis."}
	}
	return sessionURI, nil
}

// validSessionURI menerima hanya URI https (sesi Google asli) atau
// http ke loopback (server mock tes). URI sesi membawa kemampuan
// upload + header Authorization ikut terkirim, jadi skema/host liar
// dari respons yang tidak terduga tidak boleh diikuti.
func validSessionURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// UploadProgress adalah hasil PUT chunk / tanya offset sesi.
type UploadProgress struct {
	// Offset adalah byte berikutnya yang diminta Google (jumlah byte
	// yang sudah diterima sesi).
	Offset int64
	// Done true bila upload selesai dan VideoID terisi.
	Done    bool
	VideoID string
}

// UploadChunk mengirim satu chunk ke sesi resumable. Respons 308
// membawa header Range byte yang sudah diterima; 200/201 membawa
// resource video selesai. Sesi kedaluwarsa menghasilkan kode
// session_not_found (404) agar worker memulai sesi baru.
func (c *Client) UploadChunk(ctx context.Context, accessToken, sessionURI string, start, total int64, mimeType string, data []byte) (UploadProgress, error) {
	if len(data) == 0 {
		return UploadProgress{}, &Error{Message: humanMessage("", 0)}
	}
	end := start + int64(len(data)) - 1
	req, err := c.sessionRequest(ctx, accessToken, sessionURI, bytes.NewReader(data))
	if err != nil {
		return UploadProgress{}, err
	}
	req.Header.Set("Content-Type", mimeType)
	req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	req.ContentLength = int64(len(data))
	return c.doSessionPUT(req)
}

// QueryUploadOffset menanyakan offset terakhir sesi (PUT kosong
// Content-Range bytes */total), dipakai sesudah putus/restart agar
// byte yang sudah diterima Google tidak dikirim ulang.
func (c *Client) QueryUploadOffset(ctx context.Context, accessToken, sessionURI string, total int64) (UploadProgress, error) {
	req, err := c.sessionRequest(ctx, accessToken, sessionURI, nil)
	if err != nil {
		return UploadProgress{}, err
	}
	req.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", total))
	req.ContentLength = 0
	return c.doSessionPUT(req)
}

func (c *Client) sessionRequest(ctx context.Context, accessToken, sessionURI string, body io.Reader) (*http.Request, error) {
	if !validSessionURI(sessionURI) {
		return nil, &Error{Code: "session_not_found", Status: http.StatusNotFound,
			Message: "Sesi upload YouTube sudah tidak berlaku. AwanPlod memulai sesi baru dari awal."}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, sessionURI, body)
	if err != nil {
		return nil, &Error{Code: "session_not_found", Status: http.StatusNotFound,
			Message: "Sesi upload YouTube sudah tidak berlaku. AwanPlod memulai sesi baru dari awal."}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	return req, nil
}

// sessionHTTPClient adalah klien khusus PUT sesi resumable: 308
// Resume Incomplete adalah jawaban protokol (byte yang sudah
// diterima ada di header Range), bukan redirect untuk diikuti.
// Klien HTTP bawaan Go mengikuti 308 + Location dan mengirim ulang
// body chunk ke sana, jadi CheckRedirect dimatikan di sini saja.
// Permintaan lain (unduh Drive yang memang redirect ke host unduhan,
// insert, thumbnail, update) tetap mengikuti redirect seperti biasa.
func (c *Client) sessionHTTPClient() *http.Client {
	clone := *c.httpClient()
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone
}

func (c *Client) doSessionPUT(req *http.Request) (UploadProgress, error) {
	resp, err := c.sessionHTTPClient().Do(req)
	if err != nil {
		// Error jaringan memuat URI sesi di URL-nya: jangan diteruskan.
		return UploadProgress{}, &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		var video struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &video); err != nil || video.ID == "" {
			return UploadProgress{}, &Error{Status: resp.StatusCode,
				Message: "Upload selesai di Google tetapi ID video tidak bisa dibaca. Periksa YouTube Studio sebelum mengulangi tugas ini."}
		}
		return UploadProgress{Done: true, VideoID: video.ID}, nil
	case http.StatusPermanentRedirect: // 308 Resume Incomplete
		progress := UploadProgress{}
		if _, rangeEnd, _, ok := parseContentRange(resp.Header.Get("Range")); ok {
			progress.Offset = rangeEnd + 1
		}
		// Range absen berarti belum ada byte yang diterima (offset 0).
		return progress, nil
	case http.StatusNotFound:
		return UploadProgress{}, &Error{Code: "session_not_found", Status: resp.StatusCode,
			Message: "Sesi upload YouTube sudah kedaluwarsa. AwanPlod memulai sesi baru dari awal."}
	default:
		return UploadProgress{}, parseGoogleError(resp.StatusCode, body, resp.Header)
	}
}

// SetThumbnail memasang thumbnail video (thumbnails.set). Data gambar
// kecil (<2 MB) dan sudah ada di memori pemanggil.
func (c *Client) SetThumbnail(ctx context.Context, accessToken, videoID, mimeType string, data []byte) error {
	q := url.Values{"videoId": {videoID}}
	rawURL := c.uploadBaseURL() + "/thumbnails/set?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(data))
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", mimeType)
	req.ContentLength = int64(len(data))
	return c.doSimple(req)
}

// UpdateVideoSchedule menyinkronkan jadwal tayang video yang sudah
// terupload (videos.update part=status). Privacy tetap private +
// publishAt baru; deklarasi made-for-kids/sintetis dikirim ulang agar
// tidak tereset.
func (c *Client) UpdateVideoSchedule(ctx context.Context, accessToken, videoID string, publishAt time.Time, madeForKids, containsSynthetic bool) error {
	payload := map[string]any{
		"id":     videoID,
		"status": videoStatusJSON(publishAt, madeForKids, containsSynthetic),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	q := url.Values{"part": {"status"}}
	rawURL := c.youtubeBaseURL() + "/videos?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawURL, bytes.NewReader(body))
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	return c.doSimple(req)
}

// doSimple menjalankan permintaan yang respons suksesnya tidak perlu
// dibaca isinya.
func (c *Client) doSimple(req *http.Request) error {
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return parseGoogleError(resp.StatusCode, body, resp.Header)
	}
	return nil
}
