package googleapi

// Unduhan file Google Drive lewat link berbagi (anyone-with-link),
// tanpa OAuth akun Drive dan tanpa scope drive.readonly.
//
// Dua jalur, urutan tetap:
//
//  1. Jalur utama Drive API (files.get metadata + alt=media) dengan
//     API key proyek Google yang diisi admin. API key dikirim sebagai
//     header X-Goog-Api-Key, tidak pernah sebagai query param, agar
//     tidak bocor lewat URL di log/proxy. Resource key file (bila link
//     membawanya) dikirim sebagai header X-Goog-Drive-Resource-Keys.
//     Redirect ke host lain membuang kedua header itu (klien Go
//     meneruskan header kustom lintas host secara bawaan); redirect
//     sesama host awal mempertahankannya.
//  2. Fallback endpoint unduhan publik
//     https://drive.usercontent.google.com/download?id=...&export=download&confirm=t
//     bila API key belum diisi atau ditolak Google (401/403). Redirect
//     diikuti, header Range dipakai untuk chunk/resume, ukuran/MIME
//     dibaca dari header respons.
//
// File wajib dibagikan "Siapa saja yang memiliki link". Respons HTML
// (halaman login/peringatan virus-scan/kuota) selalu ditolak bersih:
// byte HTML tidak pernah diteruskan ke pemanggil/YouTube. Chunk hanya
// diterima bila 206 dengan Content-Range persis yang diminta, atau
// 200 pada offset 0 yang panjangnya persis buffer yang diminta.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// DefaultDriveUserContentURL adalah endpoint unduhan publik Google
// Drive untuk file anyone-with-link (jalur fallback tanpa API key).
const DefaultDriveUserContentURL = "https://drive.usercontent.google.com/download"

// ShareRef adalah rujukan satu file Drive dari link berbagi: ID file
// plus resource key bila link membawanya (file lama tertentu
// membutuhkannya agar bisa diakses lewat link).
type ShareRef struct {
	ID          string
	ResourceKey string
}

// DriveFile adalah metadata satu file Drive dari link berbagi.
type DriveFile struct {
	ID          string
	Name        string
	MimeType    string
	Size        int64  // -1 bila ukuran tidak diketahui
	MD5Checksum string // kosong pada jalur fallback (tidak disediakan)
	CanDownload bool
}

// Kode error khusus link berbagi.
const (
	// CodeLinkInaccessible: link privat / file tidak ditemukan /
	// resource key kurang. Perlu campur tangan manusia (perbaiki
	// pengaturan berbagi), bukan retry otomatis.
	CodeLinkInaccessible = "drive_link_inaccessible"
	// CodeLinkHTML: Google mengembalikan halaman HTML (peringatan
	// virus-scan, kuota unduhan, atau login), bukan file.
	CodeLinkHTML = "drive_link_html"
	// CodeDownloadQuota: Google membatasi unduhan file ini sementara
	// (HTTP 429); layak dicoba lagi nanti.
	CodeDownloadQuota = "drive_download_quota"
)

const msgLinkInaccessible = "Link Google Drive tidak bisa diakses. Pastikan file dibagikan sebagai 'Siapa saja yang memiliki link' (anyone with the link) dan link-nya lengkap, lalu coba lagi."
const msgLinkHTML = "Google Drive mengembalikan halaman peringatan, bukan file. Link mungkin belum dibagikan sebagai 'Siapa saja yang memiliki link', atau kuota unduhan file ini habis untuk sementara. Periksa pengaturan berbagi file, lalu coba lagi nanti."
const msgDownloadQuota = "Kuota unduhan Google Drive untuk file ini sedang dibatasi Google. Coba lagi nanti."

// IsLinkInaccessible melaporkan link berbagi yang tidak bisa diakses
// (privat/tidak ditemukan/halaman peringatan): penolakan definitif
// yang harus dijelaskan ke operator, bukan kegagalan sementara.
func IsLinkInaccessible(err error) bool {
	switch CodeOf(err) {
	case CodeLinkInaccessible, CodeLinkHTML:
		return true
	}
	return false
}

func (c *Client) driveUserContentURL() string {
	if c != nil && c.DriveUserContentURL != "" {
		return c.DriveUserContentURL
	}
	return DefaultDriveUserContentURL
}

// ShareDownloader mengunduh file link berbagi dengan satu API key
// (boleh kosong). Keadaan apiKeyRejected diingat selama umur
// downloader (satu tugas / satu validasi form): sekali API key
// ditolak 401/403, permintaan berikutnya langsung memakai fallback
// agar tidak membayar satu permintaan gagal per chunk. Buat
// downloader baru per tugas agar API key yang baru diperbaiki admin
// langsung terpakai pada tugas berikutnya.
type ShareDownloader struct {
	client         *Client
	apiKey         string
	apiKeyRejected bool
}

// NewShareDownloader membuat downloader link berbagi. apiKey kosong
// berarti langsung jalur fallback usercontent.
func (c *Client) NewShareDownloader(apiKey string) *ShareDownloader {
	if c == nil {
		c = &Client{}
	}
	return &ShareDownloader{client: c, apiKey: apiKey}
}

func (d *ShareDownloader) useAPIKey() bool {
	return d.apiKey != "" && !d.apiKeyRejected
}

// httpClient adalah klien khusus unduhan link berbagi: salinan klien
// bersama dengan CheckRedirect yang membuang header X-Goog-Api-Key
// dan X-Goog-Drive-Resource-Keys begitu redirect menuju host yang
// berbeda dari host permintaan awal. Klien Go secara bawaan hanya
// membuang header sensitif bawaannya (Authorization dll.) lintas
// host; header kustom seperti kedua header Google itu diteruskan
// utuh ke host tujuan redirect (mis. host unduhan/CDN), padahal API
// key dan resource key hanya untuk host API awal. Redirect sesama
// host awal mempertahankan kedua header. CheckRedirect klien asal
// (bila ada) tetap dipanggil sesudah pembuangan; tanpa itu batas
// bawaan Go (10 redirect) ditegakkan di sini.
func (d *ShareDownloader) httpClient() *http.Client {
	clone := *d.client.httpClient()
	prev := clone.CheckRedirect
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			req.Header.Del("X-Goog-Api-Key")
			req.Header.Del("X-Goog-Drive-Resource-Keys")
		}
		if prev != nil {
			return prev(req, via)
		}
		if len(via) >= 10 {
			return errors.New("terlalu banyak redirect")
		}
		return nil
	}
	return &clone
}

// apiRequest membangun permintaan Drive API terautentikasi API key.
// API key hanya di header X-Goog-Api-Key (bukan query param) dan
// resource key di header X-Goog-Drive-Resource-Keys.
func (d *ShareDownloader) apiRequest(ctx context.Context, ref ShareRef, query url.Values) (*http.Request, error) {
	rawURL := d.client.driveBaseURL() + "/files/" + url.PathEscape(ref.ID)
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("X-Goog-Api-Key", d.apiKey)
	if ref.ResourceKey != "" {
		req.Header.Set("X-Goog-Drive-Resource-Keys", ref.ID+"/"+ref.ResourceKey)
	}
	return req, nil
}

// fallbackRequest membangun permintaan endpoint unduhan publik.
// confirm=t melewati halaman konfirmasi unduhan file besar; file yang
// tetap menjawab HTML (kuota/login/peringatan) ditolak pemanggil.
func (d *ShareDownloader) fallbackRequest(ctx context.Context, ref ShareRef) (*http.Request, error) {
	q := url.Values{
		"id":      {ref.ID},
		"export":  {"download"},
		"confirm": {"t"},
	}
	if ref.ResourceKey != "" {
		q.Set("resourcekey", ref.ResourceKey)
	}
	sep := "?"
	if strings.Contains(d.client.driveUserContentURL(), "?") {
		sep = "&"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		d.client.driveUserContentURL()+sep+q.Encode(), nil)
	if err != nil {
		return nil, &Error{Message: humanMessage("", 0)}
	}
	return req, nil
}

// Metadata mengambil metadata file link berbagi (ukuran/MIME/md5 bila
// jalur API). Jalur fallback memakai permintaan Range kecil
// (bytes=0-1023) dan membaca ukuran/MIME dari header respons, jadi
// ini sekaligus cek akses ringan untuk validasi form tugas: tidak ada
// unduhan penuh. Link privat menghasilkan CodeLinkInaccessible /
// CodeLinkHTML.
func (d *ShareDownloader) Metadata(ctx context.Context, ref ShareRef) (DriveFile, error) {
	if d.useAPIKey() {
		file, err := d.apiMetadata(ctx, ref)
		if err == nil {
			return file, nil
		}
		if status := StatusOf(err); status == http.StatusUnauthorized || status == http.StatusForbidden {
			// API key ditolak (salah/belum diaktifkan Drive API-nya/
			// dibatasi ke API lain): jatuh ke fallback publik.
			d.apiKeyRejected = true
		} else {
			return DriveFile{}, err
		}
	}
	return d.fallbackMetadata(ctx, ref)
}

// Probe adalah cek akses ringan saat tugas dibuat; sama dengan
// Metadata (jalur fallback-nya hanya meminta 1 KiB pertama).
func (d *ShareDownloader) Probe(ctx context.Context, ref ShareRef) (DriveFile, error) {
	return d.Metadata(ctx, ref)
}

func (d *ShareDownloader) apiMetadata(ctx context.Context, ref ShareRef) (DriveFile, error) {
	q := url.Values{
		"fields":            {"id,name,mimeType,size,md5Checksum,capabilities(canDownload)"},
		"supportsAllDrives": {"true"},
	}
	req, err := d.apiRequest(ctx, ref, q)
	if err != nil {
		return DriveFile{}, err
	}
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return DriveFile{}, &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return DriveFile{}, &Error{Status: resp.StatusCode, Message: humanMessage("", resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			// Dengan API key, file privat/tidak ada/resource key
			// kurang semuanya tampak 404: jelaskan sebagai link
			// yang belum anyone-with-link.
			return DriveFile{}, &Error{Code: CodeLinkInaccessible,
				Status: resp.StatusCode, Message: msgLinkInaccessible}
		}
		return DriveFile{}, parseGoogleError(resp.StatusCode, body, resp.Header)
	}
	var payload struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		MimeType     string `json:"mimeType"`
		Size         string `json:"size"`
		MD5Checksum  string `json:"md5Checksum"`
		Capabilities struct {
			CanDownload *bool `json:"canDownload"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return DriveFile{}, &Error{Status: resp.StatusCode,
			Message: "Respons Google tidak bisa dibaca. Coba lagi nanti."}
	}
	file := DriveFile{
		ID:          payload.ID,
		Name:        payload.Name,
		MimeType:    payload.MimeType,
		Size:        -1,
		MD5Checksum: payload.MD5Checksum,
		// canDownload absen berarti tidak ada pembatasan yang dilaporkan.
		CanDownload: payload.Capabilities.CanDownload == nil || *payload.Capabilities.CanDownload,
	}
	if file.ID == "" {
		file.ID = ref.ID
	}
	if payload.Size != "" {
		if size, err := strconv.ParseInt(payload.Size, 10, 64); err == nil {
			file.Size = size
		}
	}
	return file, nil
}

// fallbackMetadata memeriksa akses lewat endpoint publik dengan
// Range 1 KiB pertama. Ukuran dari total Content-Range (206) atau
// Content-Length (200); MIME dari Content-Type, dilengkapi tebakan
// ekstensi nama file bila Google menjawab application/octet-stream.
func (d *ShareDownloader) fallbackMetadata(ctx context.Context, ref ShareRef) (DriveFile, error) {
	req, err := d.fallbackRequest(ctx, ref)
	if err != nil {
		return DriveFile{}, err
	}
	req.Header.Set("Range", "bytes=0-1023")
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return DriveFile{}, &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	if err := checkFallbackStatus(resp); err != nil {
		return DriveFile{}, err
	}
	// Baca paling banyak 1 KiB untuk mengendus halaman HTML yang
	// menyamar tanpa Content-Type text/html.
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if looksLikeHTML(head) {
		return DriveFile{}, &Error{Code: CodeLinkHTML, Status: resp.StatusCode, Message: msgLinkHTML}
	}
	file := DriveFile{
		ID:          ref.ID,
		Name:        contentDispositionFilename(resp.Header.Get("Content-Disposition")),
		Size:        -1,
		CanDownload: true,
	}
	file.MimeType = normalizeMime(resp.Header.Get("Content-Type"), file.Name)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		// Content-Range wajib konsisten dengan probe bytes=0-1023:
		// mulai 0, start <= end <= 1023, dan end < total (total
		// diketahui dan positif; probe terkecil bytes=0-0 pun
		// menuntut total > 0). Rentang yang bohong ditolak bersih,
		// bukan dipakai menebak ukuran file.
		start, end, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != 0 || end < start || end > 1023 || total <= end {
			return DriveFile{}, &Error{Code: "drive_range_mismatch", Status: resp.StatusCode,
				Message: "Rentang byte dari Google Drive tidak konsisten dengan yang diminta, jadi ukuran file tidak bisa dipercaya. Coba lagi nanti; bila berulang, periksa link dan pengaturan berbagi file."}
		}
		file.Size = total
	case http.StatusOK:
		if resp.ContentLength >= 0 {
			file.Size = resp.ContentLength
		}
	default:
		return DriveFile{}, &Error{Status: resp.StatusCode, Message: humanMessage("", resp.StatusCode)}
	}
	if file.Size < 0 {
		return DriveFile{}, &Error{Code: "drive_size_unknown", Status: resp.StatusCode,
			Message: "Ukuran file di Google Drive tidak terbaca dari link berbagi. Coba lagi nanti; bila berulang, periksa link dan pengaturan berbagi file."}
	}
	return file, nil
}

// checkFallbackStatus memetakan status endpoint publik ke error
// bahasa manusia. HTML pada status berapa pun berarti halaman
// peringatan/login/kuota, bukan file.
func checkFallbackStatus(resp *http.Response) error {
	if isHTMLContentType(resp.Header.Get("Content-Type")) {
		return &Error{Code: CodeLinkHTML, Status: resp.StatusCode, Message: msgLinkHTML}
	}
	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests:
		return &Error{Code: CodeDownloadQuota, Status: resp.StatusCode,
			Message: msgDownloadQuota, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	case resp.StatusCode == http.StatusUnauthorized ||
		resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode == http.StatusNotFound:
		return &Error{Code: CodeLinkInaccessible, Status: resp.StatusCode, Message: msgLinkInaccessible}
	case resp.StatusCode >= 500:
		return &Error{Status: resp.StatusCode, Message: humanMessage("", resp.StatusCode),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	default:
		return &Error{Code: CodeLinkInaccessible, Status: resp.StatusCode, Message: msgLinkInaccessible}
	}
}

func isHTMLContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(contentType, ";")[0])
	}
	return strings.EqualFold(mediaType, "text/html") ||
		strings.EqualFold(mediaType, "application/xhtml+xml")
}

// looksLikeHTML mengendus awal body halaman HTML/markup. Sesudah
// BOM dan spasi awal, '<' yang diikuti huruf, '!', atau '?' adalah
// markup (<!DOCTYPE, <!--, <html, <script, <meta, <?xml, ...),
// bukan file video/gambar asli: format video/gambar yang didukung
// (MP4/MOV/WebM/MKV/AVI/MPEG, JPEG/PNG/GIF) tidak diawali pola itu.
// Daftar awalan persis (doctype/html/head/body) tidak cukup: halaman
// peringatan bisa diawali komentar, script, atau deklarasi XML.
func looksLikeHTML(head []byte) bool {
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	head = bytes.TrimLeft(head, " \t\r\n\v\f")
	if len(head) < 2 || head[0] != '<' {
		return false
	}
	c := head[1]
	return c == '!' || c == '?' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// normalizeMime membersihkan Content-Type; application/octet-stream /
// kosong dilengkapi tebakan dari ekstensi nama file bila dikenal,
// selain itu dipertahankan apa adanya (pemanggil memutuskan).
func normalizeMime(contentType, filename string) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(contentType, ";")[0])
	}
	mediaType = strings.ToLower(mediaType)
	if mediaType != "" && mediaType != "application/octet-stream" &&
		mediaType != "binary/octet-stream" {
		return mediaType
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".avi":
		return "video/x-msvideo"
	case ".mpg", ".mpeg":
		return "video/mpeg"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	}
	if mediaType == "" {
		return "application/octet-stream"
	}
	return mediaType
}

func contentDispositionFilename(header string) string {
	if header == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(header)
	if err != nil {
		return ""
	}
	if name := params["filename"]; name != "" {
		return name
	}
	return params["filename*"]
}

// DownloadRange mengunduh tepat len(buf) byte mulai dari start ke
// dalam buf (buffer chunk pemanggil, 8 MiB di worker). Validasi
// ketat di kedua jalur: 206 dengan Content-Range persis yang diminta,
// atau 200 hanya pada offset 0 yang Content-Length-nya persis
// len(buf) (file utuh memang sebesar itu). Selain itu error dan tidak
// ada byte yang diteruskan sebagai chunk sah. API key yang ditolak
// 401/403 di tengah jalan beralih ke fallback pada offset yang sama.
func (d *ShareDownloader) DownloadRange(ctx context.Context, ref ShareRef, start, total int64, buf []byte) error {
	if len(buf) == 0 {
		return nil
	}
	if d.useAPIKey() {
		err := d.downloadRange(ctx, ref, start, total, buf, true)
		if err == nil {
			return nil
		}
		if status := StatusOf(err); status == http.StatusUnauthorized || status == http.StatusForbidden {
			d.apiKeyRejected = true
		} else {
			return err
		}
	}
	return d.downloadRange(ctx, ref, start, total, buf, false)
}

func (d *ShareDownloader) downloadRange(ctx context.Context, ref ShareRef, start, total int64, buf []byte, viaAPI bool) error {
	end := start + int64(len(buf)) - 1
	var req *http.Request
	var err error
	if viaAPI {
		q := url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}
		req, err = d.apiRequest(ctx, ref, q)
	} else {
		req, err = d.fallbackRequest(ctx, ref)
	}
	if err != nil {
		return err
	}
	req.Header.Set("Range", "bytes="+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10))

	resp, err := d.httpClient().Do(req)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()

	if isHTMLContentType(resp.Header.Get("Content-Type")) {
		return &Error{Code: CodeLinkHTML, Status: resp.StatusCode, Message: msgLinkHTML}
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		rangeStart, rangeEnd, rangeTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || rangeStart != start || rangeEnd != end ||
			(total > 0 && rangeTotal != 0 && rangeTotal != total) {
			return &Error{Code: "drive_range_mismatch", Status: resp.StatusCode,
				Message: "Rentang byte dari Google Drive tidak cocok dengan yang diminta (ukuran file mungkin berubah). Streaming dibatalkan; ulangi tugas ini."}
		}
	case http.StatusOK:
		// Range diabaikan server. Hanya sah bila ini memang seluruh
		// file dan persis sebesar buffer; selain itu menolak tanpa
		// membaca body agar file utuh tidak terunduh ke memori/disk.
		if start != 0 || resp.ContentLength != int64(len(buf)) {
			return &Error{Code: "drive_range_ignored", Status: resp.StatusCode,
				Message: "Google Drive tidak menghormati permintaan rentang byte, jadi streaming dibatalkan agar file tidak terunduh utuh. Ulangi tugas ini."}
		}
	default:
		if viaAPI {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
			if resp.StatusCode == http.StatusNotFound {
				return &Error{Code: CodeLinkInaccessible, Status: resp.StatusCode, Message: msgLinkInaccessible}
			}
			return parseGoogleError(resp.StatusCode, body, resp.Header)
		}
		return checkFallbackStatus(resp)
	}
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return &Error{Code: "drive_short_read", Status: resp.StatusCode,
				Message: "Potongan file dari Google Drive lebih pendek dari yang dijanjikan metadata (ukuran file mungkin berubah). Streaming dibatalkan; ulangi tugas ini."}
		}
		// Koneksi putus di tengah body: sementara, layak dicoba lagi.
		return &Error{Message: humanMessage("", 0)}
	}
	if start == 0 && looksLikeHTML(buf) {
		return &Error{Code: CodeLinkHTML, Status: resp.StatusCode, Message: msgLinkHTML}
	}
	return nil
}

// DownloadSmall mengunduh file kecil utuh ke memori (thumbnail, maks
// maxBytes) lewat jalur yang sama, dan mengembalikan MIME-nya dari
// magic bytes gambar. Magic bytes JPEG/PNG/GIF wajib: header
// Content-Type image/* saja tidak cukup (halaman HTML/peringatan
// bisa menyamar dengan header itu), dan MIME yang dikembalikan
// selalu dari magic bytes, bukan header. Melebihi batas
// menghasilkan kode file_too_large; halaman HTML ditolak bersih.
func (d *ShareDownloader) DownloadSmall(ctx context.Context, ref ShareRef, maxBytes int64) ([]byte, string, error) {
	if d.useAPIKey() {
		data, mimeType, err := d.downloadSmall(ctx, ref, maxBytes, true)
		if err == nil {
			return data, mimeType, nil
		}
		if status := StatusOf(err); status == http.StatusUnauthorized || status == http.StatusForbidden {
			d.apiKeyRejected = true
		} else {
			return nil, "", err
		}
	}
	return d.downloadSmall(ctx, ref, maxBytes, false)
}

func (d *ShareDownloader) downloadSmall(ctx context.Context, ref ShareRef, maxBytes int64, viaAPI bool) ([]byte, string, error) {
	var req *http.Request
	var err error
	if viaAPI {
		q := url.Values{"alt": {"media"}, "supportsAllDrives": {"true"}}
		req, err = d.apiRequest(ctx, ref, q)
	} else {
		req, err = d.fallbackRequest(ctx, ref)
	}
	if err != nil {
		return nil, "", err
	}
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return nil, "", &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	if isHTMLContentType(resp.Header.Get("Content-Type")) {
		return nil, "", &Error{Code: CodeLinkHTML, Status: resp.StatusCode, Message: msgLinkHTML}
	}
	if resp.StatusCode != http.StatusOK {
		if viaAPI {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
			if resp.StatusCode == http.StatusNotFound {
				return nil, "", &Error{Code: CodeLinkInaccessible, Status: resp.StatusCode, Message: msgLinkInaccessible}
			}
			return nil, "", parseGoogleError(resp.StatusCode, body, resp.Header)
		}
		return nil, "", checkFallbackStatus(resp)
	}
	if resp.ContentLength > maxBytes {
		return nil, "", &Error{Code: "file_too_large", Status: resp.StatusCode,
			Message: "File thumbnail melebihi batas ukuran YouTube (maksimal 2 MB). Kecilkan thumbnail di Drive, lalu ulangi."}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", &Error{Status: resp.StatusCode, Message: humanMessage("", 0)}
	}
	if int64(len(data)) > maxBytes {
		return nil, "", &Error{Code: "file_too_large", Status: resp.StatusCode,
			Message: "File thumbnail melebihi batas ukuran YouTube (maksimal 2 MB). Kecilkan thumbnail di Drive, lalu ulangi."}
	}
	if looksLikeHTML(data) {
		return nil, "", &Error{Code: CodeLinkHTML, Status: resp.StatusCode, Message: msgLinkHTML}
	}
	mimeType := sniffImageMime(data)
	if mimeType == "" {
		return nil, "", &Error{Code: "drive_thumbnail_invalid", Status: resp.StatusCode,
			Message: "File thumbnail di Drive bukan gambar JPEG/PNG/GIF yang valid. Ganti thumbnail di Drive dengan gambar JPEG, PNG, atau GIF, lalu ulangi."}
	}
	return data, mimeType, nil
}

// sniffImageMime mengenali JPEG/PNG/GIF dari magic bytes-nya.
func sniffImageMime(data []byte) string {
	switch {
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "image/jpeg"
	case len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a"):
		return "image/gif"
	}
	return ""
}
