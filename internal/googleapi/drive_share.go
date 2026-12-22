package googleapi

// Unduhan file Google Drive lewat link berbagi (anyone-with-link),
// tanpa OAuth akun Drive dan tanpa scope drive.readonly.
// Satu-satunya jalur adalah endpoint unduhan publik
// https://drive.usercontent.google.com/download?id=...&export=download&confirm=t
// (resourcekey diteruskan bila link membawanya). Redirect diikuti,
// header Range dipakai untuk chunk/resume, ukuran/MIME dibaca dari
// header respons.
//
// File wajib dibagikan "Siapa saja yang memiliki link". Respons HTML
// (halaman login/peringatan virus-scan/kuota) selalu ditolak bersih:
// byte HTML tidak pernah diteruskan ke pemanggil/YouTube. Chunk hanya
// diterima bila 206 dengan Content-Range persis yang diminta, atau
// 200 pada offset 0 yang panjangnya persis buffer yang diminta.

import (
	"bytes"
	"context"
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
// Drive untuk file anyone-with-link.
const DefaultDriveUserContentURL = "https://drive.usercontent.google.com/download"

// ShareRef adalah rujukan satu file Drive dari link berbagi: ID file
// plus resource key bila link membawanya (file lama tertentu
// membutuhkannya agar bisa diakses lewat link).
type ShareRef struct {
	ID          string
	ResourceKey string
}

// DriveFile adalah metadata satu file Drive dari link berbagi,
// dibaca dari header respons endpoint publik.
type DriveFile struct {
	ID          string
	Name        string
	MimeType    string
	Size        int64 // -1 bila ukuran tidak diketahui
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

// ShareDownloader mengunduh file link berbagi lewat endpoint publik.
type ShareDownloader struct {
	client *Client
}

// NewShareDownloader membuat downloader link berbagi.
func (c *Client) NewShareDownloader() *ShareDownloader {
	if c == nil {
		c = &Client{}
	}
	return &ShareDownloader{client: c}
}

// httpClient adalah klien khusus unduhan link berbagi: salinan klien
// bersama dengan CheckRedirect yang menegakkan batas bawaan Go
// (10 redirect) bila klien asal tidak punya CheckRedirect sendiri.
func (d *ShareDownloader) httpClient() *http.Client {
	clone := *d.client.httpClient()
	prev := clone.CheckRedirect
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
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

// request membangun permintaan endpoint unduhan publik. confirm=t
// melewati halaman konfirmasi unduhan file besar; file yang tetap
// menjawab HTML (kuota/login/peringatan) ditolak pemanggil.
func (d *ShareDownloader) request(ctx context.Context, ref ShareRef) (*http.Request, error) {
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

// Metadata memeriksa akses file link berbagi dengan permintaan Range
// kecil (bytes=0-1023) dan membaca ukuran/MIME dari header respons,
// jadi ini sekaligus cek akses ringan untuk validasi form tugas:
// tidak ada unduhan penuh. Link privat menghasilkan
// CodeLinkInaccessible / CodeLinkHTML.
func (d *ShareDownloader) Metadata(ctx context.Context, ref ShareRef) (DriveFile, error) {
	req, err := d.request(ctx, ref)
	if err != nil {
		return DriveFile{}, err
	}
	req.Header.Set("Range", "bytes=0-1023")
	resp, err := d.httpClient().Do(req)
	if err != nil {
		return DriveFile{}, &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	if err := checkStatus(resp); err != nil {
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

// Probe adalah cek akses ringan saat tugas dibuat; sama dengan
// Metadata (hanya meminta 1 KiB pertama).
func (d *ShareDownloader) Probe(ctx context.Context, ref ShareRef) (DriveFile, error) {
	return d.Metadata(ctx, ref)
}

// checkStatus memetakan status endpoint publik ke error bahasa
// manusia. HTML pada status berapa pun berarti halaman
// peringatan/login/kuota, bukan file.
func checkStatus(resp *http.Response) error {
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
// ketat: 206 dengan Content-Range persis yang diminta, atau 200
// hanya pada offset 0 yang Content-Length-nya persis len(buf) (file
// utuh memang sebesar itu). Selain itu error dan tidak ada byte yang
// diteruskan sebagai chunk sah.
func (d *ShareDownloader) DownloadRange(ctx context.Context, ref ShareRef, start, total int64, buf []byte) error {
	if len(buf) == 0 {
		return nil
	}
	end := start + int64(len(buf)) - 1
	req, err := d.request(ctx, ref)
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
		return checkStatus(resp)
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
// maxBytes) dan mengembalikan MIME-nya dari magic bytes gambar.
// Magic bytes JPEG/PNG/GIF wajib: header Content-Type image/* saja
// tidak cukup (halaman HTML/peringatan bisa menyamar dengan header
// itu), dan MIME yang dikembalikan selalu dari magic bytes, bukan
// header. Melebihi batas menghasilkan kode file_too_large; halaman
// HTML ditolak bersih.
func (d *ShareDownloader) DownloadSmall(ctx context.Context, ref ShareRef, maxBytes int64) ([]byte, string, error) {
	req, err := d.request(ctx, ref)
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
		return nil, "", checkStatus(resp)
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
