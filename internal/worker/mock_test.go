package worker_test

// Mock Google Drive link berbagi + YouTube + token OAuth (httptest).
// Tidak ada kredensial Google asli: endpoint usercontent link
// berbagi melayani file; sesi resumable, Range, kuota,
// invalid_grant, dan putus di tengah disimulasikan di sini.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/worker"
)

const (
	videoFileID = "fileVideo1234567"
	thumbFileID = "fileThumb1234567"
)

type mockSession struct {
	data   []byte
	offset int64
	total  int64
}

type mockGoogle struct {
	mu sync.Mutex

	video     []byte
	videoMime string
	thumb     []byte
	thumbMime string
	thumbSize int64 // 0 = len(thumb)

	// Perilaku gagal yang diatur tes.
	tokenFailFor     string // refresh token yang dijawab invalid_grant
	tokenScopeFor    map[string]string
	insertStatus     int
	insertReason     string
	insertRetryAfter string
	metaStatus       map[string]int
	thumbSetStatus   []int
	// putHook: kembalikan handled=true untuk mengambil alih respons PUT
	// chunk (mis. simpan byte lalu 500 = ack hilang).
	putHook func(m *mockGoogle, sess *mockSession, start int64, data []byte, w http.ResponseWriter) bool
	// queryHook serupa untuk PUT tanya offset.
	queryHook func(m *mockGoogle, sess *mockSession, w http.ResponseWriter) bool
	// driveRangeHook: handled=true mengambil alih respons Range Drive.
	driveRangeHook func(m *mockGoogle, fileID string, start, end int64, w http.ResponseWriter) bool
	onDriveRange   func(start int64)

	// Catatan untuk asersi.
	tokenCount  map[string]int
	metaCount   int
	driveRanges []string
	// Jalur link berbagi yang terpakai.
	usercontentHits  int
	usercontentQuery string
	insertCount      int
	insertQuery      string
	insertBody       map[string]any
	sessions         map[string]*mockSession
	sessionSeq       int
	putStarts        []int64
	queryCount       int
	resentBytes      int64
	thumbSetCount    int
	updateCount      int
	updateBody       map[string]any
	videoID          string
	sessionURIs      []string
	// Playlist.
	playlistCreateCount int
	playlistAddCount    int
	playlistItems       map[string]map[string]bool
	playlistAddFail     bool
}

func newMockGoogle(video []byte) *mockGoogle {
	return &mockGoogle{
		video:         video,
		videoMime:     "video/mp4",
		thumb:         append([]byte("\x89PNG\r\n\x1a\n"), []byte("THUMBNAILDATA")...),
		thumbMime:     "image/png",
		tokenScopeFor: map[string]string{},
		metaStatus:    map[string]int{},
		tokenCount:    map[string]int{},
		sessions:      map[string]*mockSession{},
		videoID:       "videoHasil123",
		playlistItems: map[string]map[string]bool{},
	}
}

func writeGoogleError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"code":%d,"errors":[{"reason":%q,"message":"mock"}]}}`, status, reason)
}

func (m *mockGoogle) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case r.URL.Path == "/token":
			m.handleToken(w, r)
		case r.URL.Path == "/usercontent/download":
			m.handleUserContent(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/upload/youtube/v3/videos":
			m.handleInsert(w, r)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/session/"):
			m.handleSessionPUT(w, r)
		case r.URL.Path == "/upload/youtube/v3/thumbnails/set":
			m.handleThumbnailSet(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/youtube/v3/playlists":
			m.playlistCreateCount++
			fmt.Fprintf(w, `{"id":"PLbaru%d"}`, m.playlistCreateCount)
		case r.Method == http.MethodGet && r.URL.Path == "/youtube/v3/playlistItems":
			items := []map[string]any{}
			if m.playlistItems[r.URL.Query().Get("playlistId")][r.URL.Query().Get("videoId")] {
				items = append(items, map[string]any{"id": "item1"})
			}
			json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPost && r.URL.Path == "/youtube/v3/playlistItems":
			if m.playlistAddFail {
				writeGoogleError(w, http.StatusForbidden, "playlistForbidden")
				return
			}
			var body struct {
				Snippet struct {
					PlaylistID string `json:"playlistId"`
					ResourceID struct {
						VideoID string `json:"videoId"`
					} `json:"resourceId"`
				} `json:"snippet"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			m.playlistAddCount++
			if m.playlistItems[body.Snippet.PlaylistID] == nil {
				m.playlistItems[body.Snippet.PlaylistID] = map[string]bool{}
			}
			m.playlistItems[body.Snippet.PlaylistID][body.Snippet.ResourceID.VideoID] = true
			fmt.Fprint(w, `{"id":"itemBaru"}`)
		case r.Method == http.MethodPut && r.URL.Path == "/youtube/v3/videos":
			m.updateCount++
			body, _ := io.ReadAll(r.Body)
			json.Unmarshal(body, &m.updateBody)
			fmt.Fprintf(w, `{"id":%q}`, m.videoID)
		default:
			http.NotFound(w, r)
		}
	}
}

func (m *mockGoogle) handleToken(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	refresh := r.PostFormValue("refresh_token")
	m.tokenCount[refresh]++
	if refresh == m.tokenFailFor {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant","error_description":"mock"}`)
		return
	}
	scope := "https://www.googleapis.com/auth/youtube.upload " +
		"https://www.googleapis.com/auth/youtube.force-ssl " +
		"https://www.googleapis.com/auth/youtube.readonly"
	if override, ok := m.tokenScopeFor[refresh]; ok {
		scope = override
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"access_token":"access-%s","expires_in":3600,"scope":%q}`, refresh, scope)
}

// handleUserContent melayani endpoint unduhan publik link berbagi:
// metadata probe (Range kecil) dan chunk memakai Range yang sama,
// thumbnail utuh. metaStatus mensimulasikan link privat (halaman
// HTML login) di jalur ini.
func (m *mockGoogle) handleUserContent(w http.ResponseWriter, r *http.Request) {
	m.usercontentHits++
	m.usercontentQuery = r.URL.RawQuery
	fileID := r.URL.Query().Get("id")
	if status := m.metaStatus[fileID]; status != 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<!DOCTYPE html><html><body>Sign in to Google Drive</body></html>")
		return
	}
	if fileID == thumbFileID {
		w.Header().Set("Content-Type", m.thumbMime)
		w.Write(m.thumb)
		return
	}
	if fileID != videoFileID {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "<!DOCTYPE html><html><body>Not found</body></html>")
		return
	}
	// Probe metadata: Range 0-1023 dijawab header ukuran/MIME.
	if r.Header.Get("Range") == "bytes=0-1023" {
		m.metaCount++
		end := int64(1023)
		if end >= int64(len(m.video)) {
			end = int64(len(m.video)) - 1
		}
		w.Header().Set("Content-Type", m.videoMime)
		w.Header().Set("Content-Disposition", `attachment; filename="video.mp4"`)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", end, len(m.video)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(m.video[:end+1])
		return
	}
	m.serveVideoRange(w, r, fileID)
}

func (m *mockGoogle) serveVideoRange(w http.ResponseWriter, r *http.Request, fileID string) {
	rangeHeader := r.Header.Get("Range")
	m.driveRanges = append(m.driveRanges, rangeHeader)
	var start, end int64
	fmt.Sscanf(rangeHeader, "bytes=%d-%d", &start, &end)
	if m.onDriveRange != nil {
		m.onDriveRange(start)
	}
	if m.driveRangeHook != nil && m.driveRangeHook(m, fileID, start, end, w) {
		return
	}
	if end >= int64(len(m.video)) {
		end = int64(len(m.video)) - 1
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(m.video)))
	w.WriteHeader(http.StatusPartialContent)
	w.Write(m.video[start : end+1])
}

func (m *mockGoogle) handleInsert(w http.ResponseWriter, r *http.Request) {
	m.insertCount++
	m.insertQuery = r.URL.RawQuery
	body, _ := io.ReadAll(r.Body)
	json.Unmarshal(body, &m.insertBody)
	if m.insertStatus != 0 {
		reason := m.insertReason
		if reason == "" {
			reason = "backendError"
		}
		if m.insertRetryAfter != "" {
			w.Header().Set("Retry-After", m.insertRetryAfter)
		}
		writeGoogleError(w, m.insertStatus, reason)
		return
	}
	total, _ := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
	m.sessionSeq++
	id := fmt.Sprintf("SESI-RAHASIA-%d", m.sessionSeq)
	m.sessions[id] = &mockSession{data: make([]byte, total), total: total}
	uri := "http://" + r.Host + "/upload/session/" + id
	m.sessionURIs = append(m.sessionURIs, uri)
	w.Header().Set("Location", uri)
	w.WriteHeader(http.StatusOK)
}

func (m *mockGoogle) handleSessionPUT(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/upload/session/")
	sess, ok := m.sessions[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	contentRange := r.Header.Get("Content-Range")
	if strings.HasPrefix(contentRange, "bytes */") {
		m.queryCount++
		if m.queryHook != nil && m.queryHook(m, sess, w) {
			return
		}
		m.writeSessionProgress(w, sess)
		return
	}
	var start, end, total int64
	fmt.Sscanf(contentRange, "bytes %d-%d/%d", &start, &end, &total)
	data, _ := io.ReadAll(r.Body)
	m.putStarts = append(m.putStarts, start)
	if start < sess.offset {
		overlap := sess.offset - start
		if overlap > int64(len(data)) {
			overlap = int64(len(data))
		}
		m.resentBytes += overlap
	}
	if m.putHook != nil && m.putHook(m, sess, start, data, w) {
		return
	}
	m.storeChunk(sess, start, data)
	m.writeSessionProgress(w, sess)
}

func (m *mockGoogle) storeChunk(sess *mockSession, start int64, data []byte) {
	copy(sess.data[start:], data)
	if end := start + int64(len(data)); end > sess.offset {
		sess.offset = end
	}
}

func (m *mockGoogle) writeSessionProgress(w http.ResponseWriter, sess *mockSession) {
	if sess.offset >= sess.total {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":%q}`, m.videoID)
		return
	}
	if sess.offset > 0 {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", sess.offset-1))
	}
	w.WriteHeader(http.StatusPermanentRedirect)
}

func (m *mockGoogle) handleThumbnailSet(w http.ResponseWriter, r *http.Request) {
	m.thumbSetCount++
	io.ReadAll(r.Body)
	if len(m.thumbSetStatus) > 0 {
		status := m.thumbSetStatus[0]
		m.thumbSetStatus = m.thumbSetStatus[1:]
		if status != http.StatusOK {
			writeGoogleError(w, status, "invalidThumbnail")
			return
		}
	}
	fmt.Fprint(w, `{"items":[]}`)
}

// --- Lingkungan tes worker ---

var testSecret = []byte("awanplod-worker-test-secret-0123456789")

type workerEnv struct {
	t         *testing.T
	dir       string
	st        *store.Store
	mock      *mockGoogle
	srv       *httptest.Server
	now       time.Time
	logBuf    *bytes.Buffer
	channelID int64
	adminID   int64
	worker    *worker.Worker
}

func newWorkerEnv(t *testing.T, video []byte) *workerEnv {
	t.Helper()
	env := &workerEnv{
		t:      t,
		dir:    t.TempDir(),
		mock:   newMockGoogle(video),
		now:    time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
		logBuf: &bytes.Buffer{},
	}
	env.srv = httptest.NewServer(env.mock.handler())
	t.Cleanup(env.srv.Close)

	st, err := store.Open(env.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	env.st = st
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	env.adminID = admin.ID
	box := secretbox.New(testSecret)
	secretEnc, err := box.Encrypt(secretbox.ContextGoogleClientSecret, "client-secret-mock")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveGoogleCredentials(ctx, "client-id-mock", secretEnc); err != nil {
		t.Fatal(err)
	}
	channelEnc, _ := box.Encrypt(secretbox.ContextChannelRefreshToken, "refresh-channel")
	channel, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", channelEnc, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	env.channelID = channel.ID
	env.worker = env.newWorker(worker.Options{})
	return env
}

func (env *workerEnv) googleClient() *googleapi.Client {
	return &googleapi.Client{
		TokenURL:            env.srv.URL + "/token",
		YouTubeBaseURL:      env.srv.URL + "/youtube/v3",
		UploadBaseURL:       env.srv.URL + "/upload/youtube/v3",
		DriveUserContentURL: env.srv.URL + "/usercontent/download",
	}
}

func (env *workerEnv) newWorker(opts worker.Options) *worker.Worker {
	if opts.ChunkSize == 0 {
		opts.ChunkSize = 16
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return env.now }
	}
	if opts.Sleep == nil {
		opts.Sleep = func(ctx context.Context, d time.Duration) error { return nil }
	}
	if opts.Backoff == nil {
		opts.Backoff = func(attempt int) time.Duration { return time.Minute }
	}
	if opts.Logger == nil {
		opts.Logger = log.New(env.logBuf, "", 0)
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = 10 * time.Millisecond
	}
	return worker.New(env.st, testSecret, env.googleClient(), opts)
}

func (env *workerEnv) makeTask(publishAt time.Time, withThumb bool) store.Task {
	env.t.Helper()
	thumbID := ""
	if withThumb {
		thumbID = thumbFileID
	}
	task, err := env.st.CreateTask(context.Background(), store.NewTask{
		ChannelID:            env.channelID,
		DriveVideoFileID:     videoFileID,
		DriveThumbnailFileID: thumbID,
		Title:                "Video Uji",
		Description:          "Deskripsi uji",
		Tags:                 []string{"musik", "santai"},
		CategoryID:           "10",
		ContainsSynthetic:    true,
		PublishAt:            publishAt,
		Timezone:             "WIB",
		CreatedBy:            env.adminID,
	})
	if err != nil {
		env.t.Fatal(err)
	}
	return task
}

func (env *workerEnv) process() bool {
	env.t.Helper()
	processed, err := env.worker.ProcessNext(context.Background())
	if err != nil {
		env.t.Fatalf("ProcessNext: %v", err)
	}
	return processed
}

func (env *workerEnv) task(id int64) store.Task {
	env.t.Helper()
	task, err := env.st.TaskByID(context.Background(), id)
	if err != nil {
		env.t.Fatal(err)
	}
	return task
}

func patternVideo(n int) []byte {
	video := make([]byte, n)
	for i := range video {
		video[i] = byte(i % 251)
	}
	return video
}

func (env *workerEnv) dataDirFiles() []string {
	env.t.Helper()
	matches, err := filepath.Glob(filepath.Join(env.dir, "*"))
	if err != nil {
		env.t.Fatal(err)
	}
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		names = append(names, filepath.Base(match))
	}
	return names
}
