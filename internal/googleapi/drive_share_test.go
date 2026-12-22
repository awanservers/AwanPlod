package googleapi_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/awanservers/AwanPlod/internal/googleapi"
)

// Satu-satunya jalur: endpoint publik usercontent dengan confirm=t +
// resourcekey, redirect diikuti, Range dipertahankan sesudah
// redirect, resume dari offset tengah jalan.
func TestLinkShareUsercontentMetadataRangeResume(t *testing.T) {
	content := []byte("0123456789abcdef")
	var query, cdnRange string
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/usercontent/download":
			query = r.URL.RawQuery
			http.Redirect(w, r, "/cdn/file123", http.StatusFound)
		case "/cdn/file123":
			cdnRange = r.Header.Get("Range")
			var start, end int
			fmt.Sscanf(cdnRange, "bytes=%d-%d", &start, &end)
			if end >= len(content) {
				end = len(content) - 1
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Disposition", `attachment; filename="video.mp4"`)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(content)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(content[start : end+1])
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	drive := client.NewShareDownloader()
	ref := googleapi.ShareRef{ID: "file123", ResourceKey: "rk-abc"}
	meta, err := drive.Metadata(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Size != 16 || meta.MimeType != "video/mp4" || meta.Name != "video.mp4" {
		t.Errorf("metadata = %+v", meta)
	}
	for _, want := range []string{"id=file123", "export=download", "confirm=t", "resourcekey=rk-abc"} {
		if !strings.Contains(query, want) {
			t.Errorf("query %q tidak mengandung %q", query, want)
		}
	}
	buf := make([]byte, 4)
	if err := drive.DownloadRange(ctx, ref, 8, 16, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "89ab" || cdnRange != "bytes=8-11" {
		t.Errorf("resume buf=%q range=%q", buf, cdnRange)
	}
}

// Probe Range kecil, ukuran dari Content-Range total, MIME
// dilengkapi ekstensi nama file, thumbnail kecil diendus magic
// bytes-nya.
func TestLinkShareProbeDanThumbnail(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("isi-png")...)
	var probeRange string
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/usercontent/download" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("id") {
		case "video123":
			probeRange = r.Header.Get("Range")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", `attachment; filename="lagu.webm"`)
			w.Header().Set("Content-Range", "bytes 0-15/16")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "0123456789abcdef")
		case "thumb123":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(png)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	drive := client.NewShareDownloader()
	meta, err := drive.Probe(ctx, googleapi.ShareRef{ID: "video123"})
	if err != nil {
		t.Fatal(err)
	}
	if probeRange != "bytes=0-1023" {
		t.Errorf("probe harus Range kecil, dapat %q", probeRange)
	}
	if meta.Size != 16 || meta.MimeType != "video/webm" {
		t.Errorf("metadata = %+v", meta)
	}
	data, mimeType, err := drive.DownloadSmall(ctx, googleapi.ShareRef{ID: "thumb123"}, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	if mimeType != "image/png" || string(data) != string(png) {
		t.Errorf("thumbnail mime=%q data=%q", mimeType, data)
	}
}

// Link privat / halaman peringatan ditolak bersih di semua jalur:
// tidak ada byte HTML yang diteruskan sebagai file.
func TestLinkSharePrivatDanHTMLDitolak(t *testing.T) {
	ctx := context.Background()
	htmlPage := "<!DOCTYPE html><html><head><title>Google Drive</title></head><body>Sign in</body></html>"

	// Halaman HTML (login/peringatan) dengan Content-Type html.
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, htmlPage)
	})
	drive := client.NewShareDownloader()
	if _, err := drive.Probe(ctx, googleapi.ShareRef{ID: "privat123"}); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
		t.Errorf("probe HTML = %v, mau %s", err, googleapi.CodeLinkHTML)
	}
	buf := make([]byte, 64)
	if err := drive.DownloadRange(ctx, googleapi.ShareRef{ID: "privat123"}, 0, 64, buf); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
		t.Errorf("range HTML = %v, mau %s", err, googleapi.CodeLinkHTML)
	}
	if _, _, err := drive.DownloadSmall(ctx, googleapi.ShareRef{ID: "privat123"}, 2<<20); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
		t.Errorf("thumbnail HTML = %v, mau %s", err, googleapi.CodeLinkHTML)
	}

	// Menyamar octet-stream tetapi isinya HTML: endusan menolak.
	client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(htmlPage)-1, len(htmlPage)))
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, htmlPage)
	})
	drive = client.NewShareDownloader()
	if _, err := drive.Probe(ctx, googleapi.ShareRef{ID: "privat123"}); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
		t.Errorf("probe HTML menyamar = %v, mau %s", err, googleapi.CodeLinkHTML)
	}
	if err := drive.DownloadRange(ctx, googleapi.ShareRef{ID: "privat123"}, 0, int64(len(htmlPage)), make([]byte, len(htmlPage))); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
		t.Errorf("range HTML menyamar = %v, mau %s", err, googleapi.CodeLinkHTML)
	}

	// Status 404/403: link tidak bisa diakses.
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		})
		_, err := client.NewShareDownloader().Probe(ctx, googleapi.ShareRef{ID: "privat123"})
		if googleapi.CodeOf(err) != googleapi.CodeLinkInaccessible {
			t.Errorf("status %d = %v, mau %s", status, err, googleapi.CodeLinkInaccessible)
		}
	}
}

// Validasi chunk ketat: 206 harus persis, 200 hanya offset 0 dengan
// panjang persis buffer, body pendek ditolak.
func TestLinkShareRangeValidasi(t *testing.T) {
	ctx := context.Background()
	ref := googleapi.ShareRef{ID: "file123"}

	// 200 Range diabaikan, file lebih besar dari buffer: tolak.
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		io.WriteString(w, strings.Repeat("x", 16))
	})
	err := client.NewShareDownloader().DownloadRange(ctx, ref, 0, 16, make([]byte, 4))
	if googleapi.CodeOf(err) != "drive_range_ignored" {
		t.Errorf("200 panjang tidak cocok harus drive_range_ignored, dapat %v", err)
	}
	// 200 pada offset >0 selalu tolak walau panjang cocok.
	err = client.NewShareDownloader().DownloadRange(ctx, ref, 4, 16, make([]byte, 16))
	if googleapi.CodeOf(err) != "drive_range_ignored" {
		t.Errorf("200 offset>0 harus drive_range_ignored, dapat %v", err)
	}
	// 200 offset 0 panjang persis buffer (file utuh sebesar itu): sah.
	buf := make([]byte, 16)
	if err := client.NewShareDownloader().DownloadRange(ctx, ref, 0, 16, buf); err != nil {
		t.Errorf("200 offset 0 panjang persis harus sah: %v", err)
	}
	// 206 body pendek.
	client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-3/16")
		w.Header().Set("Content-Length", "2")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "ab")
	})
	err = client.NewShareDownloader().DownloadRange(ctx, ref, 0, 16, make([]byte, 4))
	if googleapi.CodeOf(err) != "drive_short_read" {
		t.Errorf("body pendek harus drive_short_read, dapat %v", err)
	}
	// Content-Range meleset.
	client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 4-7/16")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "abcd")
	})
	err = client.NewShareDownloader().DownloadRange(ctx, ref, 0, 16, make([]byte, 4))
	if googleapi.CodeOf(err) != "drive_range_mismatch" {
		t.Errorf("range meleset harus drive_range_mismatch, dapat %v", err)
	}
}

// Kuota unduhan 429: retryable dengan pesan kuota jelas.
func TestLinkShareKuota429(t *testing.T) {
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err := client.NewShareDownloader().Probe(context.Background(), googleapi.ShareRef{ID: "file123"})
	if googleapi.CodeOf(err) != googleapi.CodeDownloadQuota || !googleapi.IsRetryable(err) {
		t.Errorf("429 = %v, mau kuota retryable", err)
	}
	if !strings.Contains(err.Error(), "Kuota unduhan") {
		t.Errorf("pesan kuota = %q", err.Error())
	}
}

// Regresi M3: HTML menyamar dengan awalan apa pun (komentar, script,
// XML, meta, BOM/spasi) dan Content-Type video/gambar ditolak di
// chunk video, probe fallback, dan thumbnail. Video/thumbnail sah
// tetap lolos; thumbnail wajib magic bytes JPEG/PNG/GIF dan MIME-nya
// dari magic bytes, bukan header.
func TestLinkShareHTMLMenyamarSemuaAwalanDitolak(t *testing.T) {
	ctx := context.Background()
	variants := []string{
		"<!DOCTYPE html><html><body>peringatan</body></html>",
		"<!-- komentar --><html><body>peringatan</body></html>",
		"<script>alert(1)</script>",
		`<?xml version="1.0" encoding="UTF-8"?><html></html>`,
		`<meta charset="utf-8"><title>Drive</title>`,
		"<html><body>masuk</body></html>",
		"<head><title>Drive</title></head>",
		"<body>kuota habis</body>",
		"  \r\n\t<!-- spasi dulu --><html></html>",
		"\ufeff<script>bom dulu</script>",
		"\ufeff  <?xml version=\"1.0\"?>",
	}
	for _, body := range variants {
		// Chunk video berheader video/mp4.
		client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range",
				fmt.Sprintf("bytes 0-%d/%d", len(body)-1, len(body)))
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, body)
		})
		err := client.NewShareDownloader().DownloadRange(ctx,
			googleapi.ShareRef{ID: "file123"}, 0, int64(len(body)),
			make([]byte, len(body)))
		if googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
			t.Errorf("chunk HTML %q = %v, mau %s", body, err, googleapi.CodeLinkHTML)
		}
		// Probe fallback berheader video/mp4.
		if _, err := client.NewShareDownloader().Probe(ctx,
			googleapi.ShareRef{ID: "file123"}); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
			t.Errorf("probe HTML %q = %v, mau %s", body, err, googleapi.CodeLinkHTML)
		}
		// Thumbnail berheader image/jpeg.
		thumbClient := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			io.WriteString(w, body)
		})
		if _, _, err := thumbClient.NewShareDownloader().DownloadSmall(ctx,
			googleapi.ShareRef{ID: "thumb123"}, 2<<20); googleapi.CodeOf(err) != googleapi.CodeLinkHTML {
			t.Errorf("thumbnail HTML %q = %v, mau %s", body, err, googleapi.CodeLinkHTML)
		}
	}

	// Thumbnail bukan gambar (bukan HTML) berheader image/jpeg:
	// magic bytes tidak cocok, ditolak.
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		io.WriteString(w, "BUKAN-GAMBAR-SAMA-SEKALI")
	})
	if _, _, err := client.NewShareDownloader().DownloadSmall(ctx,
		googleapi.ShareRef{ID: "thumb123"}, 2<<20); googleapi.CodeOf(err) != "drive_thumbnail_invalid" {
		t.Errorf("thumbnail bukan gambar = %v, mau drive_thumbnail_invalid", err)
	}

	// Thumbnail sah JPEG/PNG/GIF: MIME dari magic bytes walau header
	// bohong (octet-stream / image/png untuk JPEG).
	for _, tc := range []struct {
		data       []byte
		headerMime string
		wantMime   string
	}{
		{append([]byte("\xff\xd8\xff\xe0"), []byte("jpeg")...), "image/png", "image/jpeg"},
		{append([]byte("\x89PNG\r\n\x1a\n"), []byte("png")...), "application/octet-stream", "image/png"},
		{[]byte("GIF89a-data"), "image/jpeg", "image/gif"},
		{[]byte("GIF87a-data"), "application/octet-stream", "image/gif"},
	} {
		client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.headerMime)
			w.Write(tc.data)
		})
		data, mimeType, err := client.NewShareDownloader().DownloadSmall(ctx,
			googleapi.ShareRef{ID: "thumb123"}, 2<<20)
		if err != nil || mimeType != tc.wantMime || string(data) != string(tc.data) {
			t.Errorf("thumbnail sah header %q = mime %q, %v; mau %q",
				tc.headerMime, mimeType, err, tc.wantMime)
		}
	}

	// Video sah (MP4 ftyp, WebM EBML) tetap lolos chunk + probe.
	for _, video := range [][]byte{
		append([]byte("\x00\x00\x00\x18ftypmp42"), []byte("isi-video")...),
		append([]byte("\x1a\x45\xdf\xa3"), []byte("isi-webm-1234")...),
	} {
		client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range",
				fmt.Sprintf("bytes 0-%d/%d", len(video)-1, len(video)))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(video)
		})
		buf := make([]byte, len(video))
		if err := client.NewShareDownloader().DownloadRange(ctx,
			googleapi.ShareRef{ID: "file123"}, 0, int64(len(video)), buf); err != nil {
			t.Errorf("video sah %q ditolak: %v", video[:4], err)
		}
		meta, err := client.NewShareDownloader().Probe(ctx,
			googleapi.ShareRef{ID: "file123"})
		if err != nil || meta.Size != int64(len(video)) {
			t.Errorf("probe video sah = %+v, %v", meta, err)
		}
	}
}

// Content-Range yang bohong ditolak bersih; yang
// konsisten (termasuk probe terkecil bytes=0-0 dengan total > 0)
// diterima dan ukurannya dari total.
func TestLinkShareContentRangeBohongDitolak(t *testing.T) {
	ctx := context.Background()
	video := append([]byte("\x00\x00\x00\x18ftypmp42"), []byte("isi-video-123")...)
	for _, tc := range []struct {
		contentRange string
		wantErr      bool
		wantSize     int64
	}{
		{"bytes 0-15/16", false, 16},
		{"bytes 0-0/16", false, 16},
		{"bytes 0-1023/4096", false, 4096},
		{"bytes 5-15/16", true, 0},     // start bukan 0
		{"bytes 0-16/16", true, 0},     // end == total
		{"bytes 0-15/10", true, 0},     // end >= total
		{"bytes 0-2000/3000", true, 0}, // end melewati probe 1023
		{"bytes 0-0/0", true, 0},       // total tidak positif
		{"bytes 0-15/*", true, 0},      // total tidak diketahui
		{"bytes 0-15/-16", true, 0},    // total negatif
		{"", true, 0},                  // header hilang
		{"bukan-range", true, 0},
	} {
		client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			if tc.contentRange != "" {
				w.Header().Set("Content-Range", tc.contentRange)
			}
			w.WriteHeader(http.StatusPartialContent)
			w.Write(video)
		})
		meta, err := client.NewShareDownloader().Probe(ctx,
			googleapi.ShareRef{ID: "file123"})
		if tc.wantErr {
			if googleapi.CodeOf(err) != "drive_range_mismatch" {
				t.Errorf("Content-Range %q = %v, mau drive_range_mismatch",
					tc.contentRange, err)
			}
		} else if err != nil || meta.Size != tc.wantSize {
			t.Errorf("Content-Range %q = %+v, %v; mau ukuran %d",
				tc.contentRange, meta, err, tc.wantSize)
		}
	}
}
