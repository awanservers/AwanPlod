package googleapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
)

func uploadClient(t *testing.T, handler http.HandlerFunc) *googleapi.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &googleapi.Client{
		YouTubeBaseURL:      srv.URL + "/youtube/v3",
		UploadBaseURL:       srv.URL + "/upload/youtube/v3",
		DriveUserContentURL: srv.URL + "/usercontent/download",
	}
}

func TestSesiResumableInsertPrivatePublishAt(t *testing.T) {
	publishAt := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	var insertBody map[string]any
	var insertQuery, uploadLength, uploadType string
	var sessionURI string
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/upload/youtube/v3/videos":
			insertQuery = r.URL.RawQuery
			uploadLength = r.Header.Get("X-Upload-Content-Length")
			uploadType = r.Header.Get("X-Upload-Content-Type")
			body, _ := io.ReadAll(r.Body)
			json.Unmarshal(body, &insertBody)
			sessionURI = "http://" + r.Host + "/upload/session/RAHASIA-URI"
			w.Header().Set("Location", sessionURI)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/upload/session/RAHASIA-URI":
			body, _ := io.ReadAll(r.Body)
			switch r.Header.Get("Content-Range") {
			case "bytes 0-3/8":
				if string(body) != "abcd" {
					t.Errorf("chunk pertama = %q", body)
				}
				w.Header().Set("Range", "bytes=0-3")
				w.WriteHeader(http.StatusPermanentRedirect)
			case "bytes */8":
				w.Header().Set("Range", "bytes=0-3")
				w.WriteHeader(http.StatusPermanentRedirect)
			case "bytes 4-7/8":
				fmt.Fprint(w, `{"id":"videoBaru123"}`)
			default:
				t.Errorf("Content-Range tak terduga %q", r.Header.Get("Content-Range"))
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	uri, err := client.StartResumableUpload(ctx, "token-yt", googleapi.VideoMetadata{
		Title: "Judul", Description: "Deskripsi", Tags: []string{"a", "b"},
		CategoryID: "10", PublishAt: publishAt, MadeForKids: false, ContainsSynthetic: true,
	}, 8, "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	if uri != sessionURI {
		t.Fatalf("URI sesi = %q", uri)
	}
	for _, want := range []string{"uploadType=resumable", "part=snippet%2Cstatus%2CpaidProductPlacementDetails", "notifySubscribers=false"} {
		if !strings.Contains(insertQuery, want) {
			t.Errorf("query insert %q tidak mengandung %q", insertQuery, want)
		}
	}
	if uploadLength != "8" || uploadType != "video/mp4" {
		t.Errorf("header upload = %q %q", uploadLength, uploadType)
	}
	snippet := insertBody["snippet"].(map[string]any)
	status := insertBody["status"].(map[string]any)
	if snippet["title"] != "Judul" || snippet["categoryId"] != "10" {
		t.Errorf("snippet = %v", snippet)
	}
	if status["privacyStatus"] != "private" ||
		status["publishAt"] != "2026-12-25T02:00:00Z" ||
		status["selfDeclaredMadeForKids"] != false ||
		status["containsSyntheticMedia"] != true {
		t.Errorf("status insert harus private+publishAt+deklarasi, dapat %v", status)
	}
	paid := insertBody["paidProductPlacementDetails"].(map[string]any)
	if paid["hasPaidProductPlacement"] != false {
		t.Errorf("deklarasi promosi berbayar harus eksplisit false, dapat %v", paid)
	}

	progress, err := client.UploadChunk(ctx, "token-yt", uri, 0, 8, "video/mp4", []byte("abcd"))
	if err != nil || progress.Done || progress.Offset != 4 {
		t.Fatalf("chunk 308 = %+v, %v", progress, err)
	}
	progress, err = client.QueryUploadOffset(ctx, "token-yt", uri, 8)
	if err != nil || progress.Done || progress.Offset != 4 {
		t.Fatalf("query offset = %+v, %v", progress, err)
	}
	progress, err = client.UploadChunk(ctx, "token-yt", uri, 4, 8, "video/mp4", []byte("efgh"))
	if err != nil || !progress.Done || progress.VideoID != "videoBaru123" {
		t.Fatalf("chunk final = %+v, %v", progress, err)
	}
}

func TestSesi404DanURIAsing(t *testing.T) {
	var sessionURI string
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		sessionURI = "http://" + r.Host + "/upload/session/hilang"
		http.NotFound(w, r)
	})
	ctx := context.Background()
	// Pancing handler untuk mendapatkan URI mock, lalu query sesi 404.
	_, _ = client.NewShareDownloader().Metadata(ctx, googleapi.ShareRef{ID: "file123"})
	_, err := client.QueryUploadOffset(ctx, "tok", sessionURI, 8)
	if googleapi.CodeOf(err) != "session_not_found" {
		t.Errorf("sesi 404 harus session_not_found, dapat %v", err)
	}
	_, err = client.QueryUploadOffset(ctx, "tok", "http://contoh-jahat.example/session", 8)
	if googleapi.CodeOf(err) != "session_not_found" {
		t.Errorf("URI http non-loopback harus ditolak session_not_found, dapat %v", err)
	}
	if strings.Contains(fmt.Sprint(err), "contoh-jahat") {
		t.Errorf("error tidak boleh memuat URI sesi: %v", err)
	}
}

func TestThumbnailDanUpdateJadwal(t *testing.T) {
	var thumbQuery, thumbType string
	var thumbBody []byte
	var updateBody map[string]any
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/upload/youtube/v3/thumbnails/set":
			thumbQuery = r.URL.RawQuery
			thumbType = r.Header.Get("Content-Type")
			thumbBody, _ = io.ReadAll(r.Body)
			fmt.Fprint(w, `{"items":[]}`)
		case r.Method == http.MethodPut && r.URL.Path == "/youtube/v3/videos":
			body, _ := io.ReadAll(r.Body)
			json.Unmarshal(body, &updateBody)
			fmt.Fprint(w, `{"id":"video123"}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	if err := client.SetThumbnail(ctx, "tok", "video123", "image/png", []byte("PNGDATA")); err != nil {
		t.Fatal(err)
	}
	if thumbQuery != "videoId=video123" || thumbType != "image/png" || string(thumbBody) != "PNGDATA" {
		t.Errorf("thumbnail = %q %q %q", thumbQuery, thumbType, thumbBody)
	}
	publishAt := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC)
	if err := client.UpdateVideoSchedule(ctx, "tok", "video123", publishAt, true, false); err != nil {
		t.Fatal(err)
	}
	status := updateBody["status"].(map[string]any)
	if updateBody["id"] != "video123" || status["privacyStatus"] != "private" ||
		status["publishAt"] != "2026-12-26T03:00:00Z" ||
		status["selfDeclaredMadeForKids"] != true ||
		status["containsSyntheticMedia"] != false {
		t.Errorf("update jadwal = %v", updateBody)
	}
}

func TestKlasifikasiErrorUpload(t *testing.T) {
	quota := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"error":{"code":403,"errors":[{"reason":"uploadLimitExceeded"}]}}`)
	})
	_, err := quota.StartResumableUpload(context.Background(), "tok", googleapi.VideoMetadata{
		Title: "x", CategoryID: "10", PublishAt: time.Now().Add(time.Hour),
	}, 8, "video/mp4")
	if !googleapi.IsQuotaExceeded(err) || googleapi.IsRetryable(err) {
		t.Errorf("uploadLimitExceeded harus kuota non-retry, dapat %v", err)
	}
}

// 308 Resume Incomplete + Location adalah jawaban protokol sesi,
// bukan redirect: klien sesi tidak boleh mengikutinya (body chunk
// akan terkirim ulang ke Location). Range tetap dibaca sebagai
// offset. Sebaliknya unduh Drive tetap mengikuti redirect.
func TestSesi308LocationTidakDiikutiDriveTetapRedirect(t *testing.T) {
	evilHits := 0
	var sessionURI string
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/session/"):
			io.ReadAll(r.Body)
			w.Header().Set("Range", "bytes=0-3")
			w.Header().Set("Location", "http://"+r.Host+"/jahat")
			w.WriteHeader(http.StatusPermanentRedirect)
		case r.URL.Path == "/jahat":
			evilHits++
			fmt.Fprint(w, `{"id":"videoJahat"}`)
		case r.URL.Path == "/usercontent/download":
			sessionURI = "http://" + r.Host + "/upload/session/abc"
			http.Redirect(w, r, "/cdn/file123", http.StatusFound)
		case r.URL.Path == "/cdn/file123":
			if r.Header.Get("Range") != "bytes=0-3" {
				t.Errorf("Range sesudah redirect Drive = %q", r.Header.Get("Range"))
			}
			w.Header().Set("Content-Range", "bytes 0-3/8")
			w.WriteHeader(http.StatusPartialContent)
			io.WriteString(w, "abcd")
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	buf := make([]byte, 4)
	if err := client.NewShareDownloader().DownloadRange(ctx, googleapi.ShareRef{ID: "file123"}, 0, 8, buf); err != nil {
		t.Fatalf("unduh Drive harus mengikuti redirect: %v", err)
	}
	if string(buf) != "abcd" {
		t.Errorf("buf Drive = %q", buf)
	}
	progress, err := client.UploadChunk(ctx, "tok", sessionURI, 0, 8, "video/mp4", []byte("abcd"))
	if err != nil || progress.Done || progress.Offset != 4 {
		t.Fatalf("308+Location harus Resume Incomplete offset 4: %+v, %v", progress, err)
	}
	progress, err = client.QueryUploadOffset(ctx, "tok", sessionURI, 8)
	if err != nil || progress.Done || progress.Offset != 4 {
		t.Fatalf("query 308+Location harus Resume Incomplete offset 4: %+v, %v", progress, err)
	}
	if evilHits != 0 {
		t.Errorf("Location 308 diikuti %d kali, tidak boleh", evilHits)
	}
}

func TestRetryAfterDiparse(t *testing.T) {
	ctx := context.Background()
	meta := googleapi.VideoMetadata{Title: "x", CategoryID: "10", PublishAt: time.Now().Add(time.Hour)}
	// Bentuk detik.
	client := uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":429,"errors":[{"reason":"rateLimitExceeded"}]}}`)
	})
	_, err := client.StartResumableUpload(ctx, "tok", meta, 8, "video/mp4")
	if !googleapi.IsRetryable(err) || googleapi.RetryAfterOf(err) != 120*time.Second {
		t.Errorf("Retry-After detik = %v dari %v", googleapi.RetryAfterOf(err), err)
	}
	// Bentuk tanggal HTTP.
	client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", time.Now().Add(90*time.Second).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"code":503,"errors":[{"reason":"backendError"}]}}`)
	})
	_, err = client.StartResumableUpload(ctx, "tok", meta, 8, "video/mp4")
	if d := googleapi.RetryAfterOf(err); d < 80*time.Second || d > 90*time.Second {
		t.Errorf("Retry-After tanggal = %v, mau ±90s", d)
	}
	// Nilai raksasa dibatasi, nilai sampah diabaikan.
	client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "999999999")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":429,"errors":[{"reason":"rateLimitExceeded"}]}}`)
	})
	_, err = client.StartResumableUpload(ctx, "tok", meta, 8, "video/mp4")
	if d := googleapi.RetryAfterOf(err); d != 24*time.Hour {
		t.Errorf("Retry-After raksasa = %v, mau dibatasi 24 jam", d)
	}
	client = uploadClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "besok saja")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"code":429,"errors":[{"reason":"rateLimitExceeded"}]}}`)
	})
	_, err = client.StartResumableUpload(ctx, "tok", meta, 8, "video/mp4")
	if d := googleapi.RetryAfterOf(err); d != 0 {
		t.Errorf("Retry-After sampah = %v, mau 0", d)
	}
}
