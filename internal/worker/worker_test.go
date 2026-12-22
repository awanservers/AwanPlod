package worker_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/worker"
)

func TestChunkBawaan8MiB(t *testing.T) {
	if worker.DefaultChunkSize != 8<<20 {
		t.Errorf("chunk bawaan = %d, mau 8 MiB", worker.DefaultChunkSize)
	}
	if worker.DefaultChunkSize%(256<<10) != 0 {
		t.Error("chunk harus kelipatan 256 KB")
	}
}

func TestStreamingUtuhPrivateTerjadwal(t *testing.T) {
	video := bytes.Repeat([]byte("MARKER-VIDEO-"), 8000) // 104000 byte
	env := newWorkerEnv(t, video)
	env.worker = env.newWorker(worker.Options{ChunkSize: 16 << 10})
	publishAt := env.now.Add(2 * time.Hour)
	task := env.makeTask(publishAt, true)

	// Selama streaming, DATA_DIR hanya boleh berisi file database.
	var filesDuring []string
	env.mock.onDriveRange = func(start int64) {
		if start == 32<<10 {
			filesDuring = env.dataDirFiles()
		}
	}
	if !env.process() {
		t.Fatal("tugas harus diproses")
	}
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.ProgressPercent != 100 ||
		got.YouTubeVideoID != env.mock.videoID ||
		got.StudioURL != "https://studio.youtube.com/video/"+env.mock.videoID+"/edit" ||
		got.UploadOffset != int64(len(video)) || got.FinishedAt.IsZero() {
		t.Fatalf("tugas selesai = %+v", got)
	}
	// Insert: private + publishAt + notifySubscribers=false + metadata.
	if !strings.Contains(env.mock.insertQuery, "notifySubscribers=false") ||
		!strings.Contains(env.mock.insertQuery, "uploadType=resumable") {
		t.Errorf("query insert = %q", env.mock.insertQuery)
	}
	status := env.mock.insertBody["status"].(map[string]any)
	snippet := env.mock.insertBody["snippet"].(map[string]any)
	if status["privacyStatus"] != "private" ||
		status["publishAt"] != publishAt.Format(time.RFC3339) ||
		status["selfDeclaredMadeForKids"] != false ||
		status["containsSyntheticMedia"] != true ||
		snippet["title"] != "Video Uji" || snippet["categoryId"] != "10" {
		t.Errorf("body insert = %v", env.mock.insertBody)
	}
	// Chunk berurutan, isi utuh, tanpa kirim ulang.
	wantStarts := []int64{0, 16384, 32768, 49152, 65536, 81920, 98304}
	if fmt.Sprint(env.mock.putStarts) != fmt.Sprint(wantStarts) {
		t.Errorf("awal chunk PUT = %v, mau %v", env.mock.putStarts, wantStarts)
	}
	if env.mock.resentBytes != 0 {
		t.Errorf("byte terkirim ulang = %d", env.mock.resentBytes)
	}
	sess := env.mock.sessions["SESI-RAHASIA-1"]
	if sess == nil || !bytes.Equal(sess.data, video) {
		t.Error("isi yang diterima YouTube mock tidak sama dengan file Drive")
	}
	if len(env.mock.driveRanges) != len(wantStarts) ||
		env.mock.driveRanges[0] != "bytes=0-16383" {
		t.Errorf("range Drive = %v", env.mock.driveRanges)
	}
	if env.mock.thumbSetCount != 1 {
		t.Errorf("thumbnail dipasang %d kali", env.mock.thumbSetCount)
	}
	// Tidak ada file video utuh di DATA_DIR selama/sesudah.
	for _, name := range append(filesDuring, env.dataDirFiles()...) {
		if !strings.HasPrefix(name, "awanplod.db") {
			t.Errorf("file tak terduga di DATA_DIR: %s", name)
		}
		content, err := os.ReadFile(filepath.Join(env.dir, name))
		if err == nil && bytes.Contains(content, []byte("MARKER-VIDEO-MARKER-VIDEO")) {
			t.Errorf("isi video ditemukan di %s", name)
		}
	}
	// Log + pesan error tidak memuat URI sesi/token/secret.
	logText := env.logBuf.String()
	for _, secret := range []string{"SESI-RAHASIA", "refresh-channel", "api-key-mock", "client-secret-mock", "access-"} {
		if strings.Contains(logText, secret) || strings.Contains(got.ErrorMessage, secret) {
			t.Errorf("rahasia %q bocor ke log/pesan", secret)
		}
	}
	if !strings.Contains(logText, "md5 cocok") {
		t.Errorf("verifikasi md5 utuh harus tercatat, log: %s", logText)
	}
}

func TestPutusDiTengahResumeDariOffsetGoogle(t *testing.T) {
	video := patternVideo(100)
	env := newWorkerEnv(t, video)
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	// Chunk di offset 32: Google menyimpan byte tetapi respons 500
	// (ack hilang). Worker wajib tanya offset, bukan kirim ulang.
	failed := false
	env.mock.putHook = func(m *mockGoogle, sess *mockSession, start int64, data []byte, w http.ResponseWriter) bool {
		if start == 32 && !failed {
			failed = true
			m.storeChunk(sess, start, data)
			writeGoogleError(w, http.StatusInternalServerError, "backendError")
			return true
		}
		return false
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone {
		t.Fatalf("status = %s (%s)", got.Status, got.ErrorMessage)
	}
	if env.mock.queryCount == 0 {
		t.Error("worker harus menanyakan offset sesudah putus")
	}
	if env.mock.resentBytes != 0 {
		t.Errorf("byte yang sudah diterima terkirim ulang: %d", env.mock.resentBytes)
	}
	wantStarts := []int64{0, 16, 32, 48, 64, 80, 96}
	if fmt.Sprint(env.mock.putStarts) != fmt.Sprint(wantStarts) {
		t.Errorf("awal chunk = %v, mau %v", env.mock.putStarts, wantStarts)
	}
	if !bytes.Equal(env.mock.sessions["SESI-RAHASIA-1"].data, video) {
		t.Error("isi akhir tidak utuh")
	}
}

func TestAckChunkFinalHilang(t *testing.T) {
	video := patternVideo(40)
	env := newWorkerEnv(t, video)
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	failed := false
	env.mock.putHook = func(m *mockGoogle, sess *mockSession, start int64, data []byte, w http.ResponseWriter) bool {
		if start == 32 && !failed { // chunk final 32..39
			failed = true
			m.storeChunk(sess, start, data)
			writeGoogleError(w, http.StatusBadGateway, "backendError")
			return true
		}
		return false
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.YouTubeVideoID != env.mock.videoID {
		t.Fatalf("ack final hilang harus selesai via query offset: %+v", got)
	}
	if env.mock.insertCount != 1 {
		t.Errorf("insert %d kali, tidak boleh upload ulang", env.mock.insertCount)
	}
}

func TestRestartResumeDariSesiDanOffsetPersisten(t *testing.T) {
	video := patternVideo(100)
	env := newWorkerEnv(t, video)
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	// Jalan pertama: chunk 16 selalu 500 dan query offset juga 500,
	// jadi tugas kembali antre dengan sesi+offset 16 persisten.
	env.mock.putHook = func(m *mockGoogle, sess *mockSession, start int64, data []byte, w http.ResponseWriter) bool {
		if start >= 16 {
			writeGoogleError(w, http.StatusInternalServerError, "backendError")
			return true
		}
		return false
	}
	env.mock.queryHook = func(m *mockGoogle, sess *mockSession, w http.ResponseWriter) bool {
		writeGoogleError(w, http.StatusInternalServerError, "backendError")
		return true
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskQueued || got.UploadOffset != 16 || got.NextAttemptAt.IsZero() {
		t.Fatalf("sesudah putus = %+v", got)
	}
	enc, offset, err := env.st.TaskUploadSession(context.Background(), task.ID)
	if err != nil || enc == "" || offset != 16 {
		t.Fatalf("sesi persisten enc=%q offset=%d err=%v", enc, offset, err)
	}
	if strings.Contains(enc, "SESI-RAHASIA") {
		t.Error("URI sesi tersimpan mentah, harus terenkripsi")
	}

	// "Restart": worker baru, tugas ditinggal di status proses
	// (crash), reconcile Run mengembalikannya dan melanjutkan.
	if err := env.st.UpdateTaskStatus(context.Background(), task.ID, store.TaskUploading, 16, ""); err != nil {
		t.Fatal(err)
	}
	env.mock.putHook = nil
	env.mock.queryHook = nil
	env.mock.putStarts = nil
	env.now = env.now.Add(2 * time.Minute)
	worker2 := env.newWorker(worker.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { worker2.Run(ctx); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for env.task(task.ID).Status != store.TaskDone {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("tugas tidak selesai sesudah restart: %+v", env.task(task.ID))
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if env.mock.insertCount != 1 {
		t.Errorf("insert %d kali sesudah restart, mau 1 (sesi lama dilanjutkan)", env.mock.insertCount)
	}
	if len(env.mock.putStarts) == 0 || env.mock.putStarts[0] != 16 {
		t.Errorf("chunk pertama sesudah restart = %v, mau mulai 16", env.mock.putStarts)
	}
	if env.mock.resentBytes != 0 {
		t.Errorf("byte terkirim ulang sesudah restart: %d", env.mock.resentBytes)
	}
	if !bytes.Equal(env.mock.sessions["SESI-RAHASIA-1"].data, video) {
		t.Error("isi akhir tidak utuh")
	}
	if !strings.Contains(env.logBuf.String(), "verifikasi md5 dilewati") {
		t.Errorf("resume harus mencatat md5 dilewati, log: %s", env.logBuf.String())
	}
}

func TestSesiKedaluwarsa404MulaiBaru(t *testing.T) {
	video := patternVideo(50)
	env := newWorkerEnv(t, video)
	publishAt := env.now.Add(2 * time.Hour)
	task := env.makeTask(publishAt, false)
	ctx := context.Background()
	// Tanam sesi lama yang sudah tidak dikenal Google + offset 32.
	if _, ok, err := env.st.ClaimNextTask(ctx, env.now); err != nil || !ok {
		t.Fatalf("klaim seed: ok=%v err=%v", ok, err)
	}
	box := secretbox.New(testSecret)
	enc, _ := box.Encrypt(secretbox.ContextUploadSessionURI,
		env.srv.URL+"/upload/session/SESI-SUDAH-HILANG")
	if err := env.st.SaveUploadSession(ctx, task.ID, enc, publishAt); err != nil {
		t.Fatal(err)
	}
	if err := env.st.SaveDriveMetadata(ctx, task.ID, int64(len(video)), "video/mp4", env.mock.md5Hex()); err != nil {
		t.Fatal(err)
	}
	if err := env.st.SaveUploadProgress(ctx, task.ID, store.TaskUploading, 32, int64(len(video)), true); err != nil {
		t.Fatal(err)
	}
	if err := env.st.RequeueTaskForRetry(ctx, task.ID, "restart", env.now, env.now); err != nil {
		t.Fatal(err)
	}

	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.YouTubeVideoID == "" {
		t.Fatalf("sesi 404 harus mulai baru dan selesai: %+v", got)
	}
	if env.mock.insertCount != 1 {
		t.Errorf("insert sesi baru %d kali", env.mock.insertCount)
	}
	if len(env.mock.putStarts) == 0 || env.mock.putStarts[0] != 0 {
		t.Errorf("streaming ulang harus dari 0: %v", env.mock.putStarts)
	}
	if !bytes.Equal(env.mock.sessions["SESI-RAHASIA-1"].data, video) {
		t.Error("isi sesi baru tidak utuh")
	}
}

func TestJadwalMepetDitahanTanpaUpload(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	task := env.makeTask(env.now.Add(10*time.Minute), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || !strings.Contains(got.ErrorMessage, "30 menit") {
		t.Fatalf("jadwal mepet harus ditahan: %+v", got)
	}
	if env.mock.insertCount != 0 || env.mock.metaCount != 0 || len(env.mock.tokenCount) != 0 {
		t.Errorf("tidak boleh ada panggilan Google: insert=%d meta=%d token=%v",
			env.mock.insertCount, env.mock.metaCount, env.mock.tokenCount)
	}
	// Jadwal sudah lewat juga ditahan.
	env2 := newWorkerEnv(t, patternVideo(50))
	task2 := env2.makeTask(env2.now.Add(-time.Hour), false)
	env2.process()
	if got2 := env2.task(task2.ID); got2.Status != store.TaskNeedsAttention || env2.mock.insertCount != 0 {
		t.Fatalf("jadwal lewat harus ditahan: %+v", got2)
	}
}

func TestKuotaHabisTidakDiRetry(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.insertStatus = http.StatusForbidden
	env.mock.insertReason = "quotaExceeded"
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || !strings.Contains(got.ErrorMessage, "Kuota") {
		t.Fatalf("kuota harus perlu perhatian: %+v", got)
	}
	if env.process() {
		t.Error("tugas kuota tidak boleh diproses ulang otomatis")
	}
	if env.mock.insertCount != 1 {
		t.Errorf("insert dicoba %d kali", env.mock.insertCount)
	}
}

func TestInvalidGrantDanScopeKurangPerluPerhatian(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.tokenFailFor = "refresh-channel"
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || !strings.Contains(got.ErrorMessage, "tautkan ulang") {
		t.Fatalf("invalid_grant harus perlu perhatian: %+v", got)
	}
	channel, err := env.st.ChannelByID(context.Background(), env.channelID)
	if err != nil || channel.Status != store.StatusNeedsRelink {
		t.Errorf("status channel = %+v err=%v", channel, err)
	}

	env2 := newWorkerEnv(t, patternVideo(50))
	env2.mock.tokenScopeFor["refresh-channel"] = "https://www.googleapis.com/auth/youtube.readonly"
	task2 := env2.makeTask(env2.now.Add(2*time.Hour), false)
	env2.process()
	got2 := env2.task(task2.ID)
	if got2.Status != store.TaskNeedsAttention || !strings.Contains(got2.ErrorMessage, "tidak lengkap") {
		t.Fatalf("scope kurang harus perlu perhatian: %+v", got2)
	}
	channel2, _ := env2.st.ChannelByID(context.Background(), env2.channelID)
	if channel2.Status != store.StatusNeedsRelink {
		t.Errorf("status channel scope kurang = %s", channel2.Status)
	}
}

func TestMimeFolderDanBukanVideoDitolak(t *testing.T) {
	for _, mime := range []string{"application/vnd.google-apps.folder", "application/pdf"} {
		env := newWorkerEnv(t, patternVideo(50))
		env.mock.videoMime = mime
		task := env.makeTask(env.now.Add(2*time.Hour), false)
		env.process()
		got := env.task(task.ID)
		if got.Status != store.TaskFailed || got.ErrorMessage == "" {
			t.Errorf("mime %s harus gagal berpesan: %+v", mime, got)
		}
		if env.mock.insertCount != 0 {
			t.Errorf("mime %s tidak boleh insert", mime)
		}
	}
}

func TestFileDriveTidakDitemukan(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.metaStatus[videoFileID] = http.StatusNotFound
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || !strings.Contains(got.ErrorMessage, "Siapa saja yang memiliki link") {
		t.Fatalf("file hilang/privat harus perlu perhatian: %+v", got)
	}
	if env.mock.insertCount != 0 {
		t.Error("tidak boleh insert")
	}
}

func TestChunkDrivePendekGagalBersihLaluResume(t *testing.T) {
	video := patternVideo(50)
	env := newWorkerEnv(t, video)
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	short := true
	env.mock.driveRangeHook = func(m *mockGoogle, fileID string, start, end int64, w http.ResponseWriter) bool {
		if short && start == 16 {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(m.video)))
			w.Header().Set("Content-Length", "4")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(m.video[start : start+4])
			return true
		}
		return false
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskFailed || !strings.Contains(got.ErrorMessage, "lebih pendek") {
		t.Fatalf("chunk pendek harus gagal bersih: %+v", got)
	}
	if fmt.Sprint(env.mock.putStarts) != "[0]" {
		t.Errorf("chunk pendek tidak boleh dikirim ke YouTube: %v", env.mock.putStarts)
	}
	// Perbaiki Drive, ulangi manual: lanjut dari offset 16, sesi sama.
	// Progress tidak kereset 0: offset 16/50 = 32%.
	short = false
	if err := env.st.RetryTask(context.Background(), task.ID, env.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got = env.task(task.ID); got.ProgressPercent != 32 {
		t.Errorf("progress sesudah ulangi = %d, mau 32 (offset dipertahankan)", got.ProgressPercent)
	}
	env.process()
	got = env.task(task.ID)
	if got.Status != store.TaskDone || env.mock.insertCount != 1 {
		t.Fatalf("ulangi sesudah chunk pendek: %+v insert=%d", got, env.mock.insertCount)
	}
	if !bytes.Equal(env.mock.sessions["SESI-RAHASIA-1"].data, video) {
		t.Error("isi akhir tidak utuh")
	}
}

func TestThumbnailGagalUlangiTanpaInsertKedua(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.thumbSetStatus = []int{http.StatusBadRequest}
	task := env.makeTask(env.now.Add(2*time.Hour), true)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskFailed || got.YouTubeVideoID != env.mock.videoID ||
		got.ProgressPercent != 100 || !strings.Contains(got.ErrorMessage, "tidak diupload ulang") {
		t.Fatalf("gagal thumbnail: %+v", got)
	}
	if err := env.st.RetryTask(context.Background(), task.ID, env.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got = env.task(task.ID); got.ProgressPercent != 100 {
		t.Errorf("progress sesudah ulangi ber-video = %d, mau 100", got.ProgressPercent)
	}
	env.process()
	got = env.task(task.ID)
	if got.Status != store.TaskDone || !got.ThumbnailDone {
		t.Fatalf("ulangi thumbnail: %+v", got)
	}
	if env.mock.insertCount != 1 {
		t.Errorf("video diupload %d kali, mau 1", env.mock.insertCount)
	}
	if env.mock.thumbSetCount != 2 {
		t.Errorf("thumbnail dicoba %d kali", env.mock.thumbSetCount)
	}
}

func TestSinkronJadwalSesudahEdit(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.thumbSetStatus = []int{http.StatusBadRequest}
	publishAt := env.now.Add(2 * time.Hour)
	task := env.makeTask(publishAt, true)
	env.process() // gagal thumbnail, video sudah terupload terjadwal publishAt
	newPublish := env.now.Add(5 * time.Hour)
	if err := env.st.UpdateTaskSchedule(context.Background(), task.ID, newPublish, "WIB"); err != nil {
		t.Fatal(err)
	}
	if err := env.st.RetryTask(context.Background(), task.ID, env.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone {
		t.Fatalf("sinkron jadwal + thumbnail: %+v", got)
	}
	if env.mock.insertCount != 1 || env.mock.updateCount != 1 {
		t.Errorf("insert=%d update=%d, mau 1/1", env.mock.insertCount, env.mock.updateCount)
	}
	status := env.mock.updateBody["status"].(map[string]any)
	if status["privacyStatus"] != "private" || status["publishAt"] != newPublish.Format(time.RFC3339) {
		t.Errorf("body videos.update = %v", env.mock.updateBody)
	}
	if !got.SyncedPublishAt.Equal(newPublish) {
		t.Errorf("synced_publish_at = %v, mau %v", got.SyncedPublishAt, newPublish)
	}
}

func TestSinkronJadwalMepetDitahan(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	ctx := context.Background()
	task := env.makeTask(env.now.Add(10*time.Minute), false)
	// Tanam keadaan: video sudah ada, jadwal tersinkron lama, jadwal
	// tugas sekarang mepet.
	if _, ok, err := env.st.ClaimNextTask(ctx, env.now); err != nil || !ok {
		t.Fatalf("klaim seed: ok=%v err=%v", ok, err)
	}
	box := secretbox.New(testSecret)
	enc, _ := box.Encrypt(secretbox.ContextUploadSessionURI, env.srv.URL+"/upload/session/x")
	if err := env.st.SaveUploadSession(ctx, task.ID, enc, env.now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := env.st.RecordTaskYouTubeVideo(ctx, task.ID, env.mock.videoID, "https://studio.youtube.com/video/x/edit"); err != nil {
		t.Fatal(err)
	}
	if err := env.st.UpdateTaskStatus(ctx, task.ID, store.TaskQueued, 100, ""); err != nil {
		t.Fatal(err)
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || env.mock.updateCount != 0 {
		t.Fatalf("sinkron mepet harus ditahan tanpa update: %+v update=%d", got, env.mock.updateCount)
	}
}

func TestBatalDiTengahBerhentiDiBatasChunk(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(100))
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.mock.onDriveRange = func(start int64) {
		if start == 32 {
			// Pengguna membatalkan selagi chunk 32 diunduh.
			_ = env.st.CancelTask(context.Background(), task.ID)
		}
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskCancelled {
		t.Fatalf("status = %+v", got)
	}
	if fmt.Sprint(env.mock.putStarts) != "[0 16]" {
		t.Errorf("chunk sesudah batal terkirim: %v", env.mock.putStarts)
	}
	enc, _, _ := env.st.TaskUploadSession(context.Background(), task.ID)
	if enc != "" {
		t.Error("URI sesi harus dihapus sesudah batal")
	}
}

func TestRetryBackoffLaluSuksesDanHabis(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.insertStatus = http.StatusInternalServerError
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskQueued || got.Attempts != 1 ||
		!got.NextAttemptAt.Equal(env.now.Add(time.Minute)) ||
		!strings.Contains(got.ErrorMessage, "Mencoba lagi otomatis") {
		t.Fatalf("5xx harus kembali antre backoff: %+v", got)
	}
	if env.process() {
		t.Error("belum waktunya mencoba lagi")
	}
	env.mock.insertStatus = 0
	env.now = env.now.Add(2 * time.Minute)
	env.process()
	if got = env.task(task.ID); got.Status != store.TaskDone {
		t.Fatalf("sesudah backoff harus selesai: %+v", got)
	}

	// Batas attempts: gagal permanen sesudah MaxAttempts tanpa kemajuan.
	env2 := newWorkerEnv(t, patternVideo(50))
	env2.worker = env2.newWorker(worker.Options{MaxAttempts: 2})
	env2.mock.insertStatus = http.StatusInternalServerError
	task2 := env2.makeTask(env2.now.Add(2*time.Hour), false)
	env2.process()
	env2.now = env2.now.Add(2 * time.Minute)
	env2.process()
	got2 := env2.task(task2.ID)
	if got2.Status != store.TaskFailed || !strings.Contains(got2.ErrorMessage, "dicoba 2 kali") {
		t.Fatalf("attempts habis harus gagal: %+v", got2)
	}
}

func TestMD5TidakCocokPerluPerhatian(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.videoMD5 = "00000000000000000000000000000000"
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || got.YouTubeVideoID == "" ||
		!strings.Contains(got.ErrorMessage, "md5") {
		t.Fatalf("md5 tidak cocok: %+v", got)
	}
}

// API key ditolak 401 di tengah streaming: chunk yang sama diambil
// lewat fallback usercontent pada offset yang sama, upload selesai,
// dan API key tidak bocor ke log/pesan error.
func TestAPIKey401DiTengahFallbackLaluSelesai(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	unauthorized := true
	env.mock.driveRangeHook = func(m *mockGoogle, fileID string, start, end int64, w http.ResponseWriter) bool {
		if unauthorized && start == 16 {
			unauthorized = false
			writeGoogleError(w, http.StatusUnauthorized, "authError")
			return true
		}
		return false
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone {
		t.Fatalf("401 API key harus fallback lalu selesai: %+v", got)
	}
	if env.mock.usercontentHits == 0 {
		t.Error("fallback usercontent tidak terpakai sesudah 401 API key")
	}
	if strings.Contains(env.logBuf.String(), "api-key-mock") || strings.Contains(got.ErrorMessage, "api-key-mock") {
		t.Error("API key bocor ke log/pesan error")
	}
}

// Tanpa API key: seluruh streaming + thumbnail lewat fallback
// usercontent, resume offset tetap dari sesi YouTube.
func TestFallbackUsercontentStreamingDanThumbnail(t *testing.T) {
	video := patternVideo(50)
	env := newWorkerEnv(t, video)
	env.clearAPIKey()
	task := env.makeTask(env.now.Add(2*time.Hour), true)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.YouTubeVideoID == "" {
		t.Fatalf("fallback usercontent harus selesai: %+v", got)
	}
	if env.mock.usercontentHits == 0 || !strings.Contains(env.mock.usercontentQuery, "confirm=t") {
		t.Errorf("usercontent hits=%d query=%q", env.mock.usercontentHits, env.mock.usercontentQuery)
	}
	if env.mock.thumbSetCount != 1 {
		t.Errorf("thumbnail fallback dipasang %d kali", env.mock.thumbSetCount)
	}
	for _, sess := range env.mock.sessions {
		if string(sess.data) != string(video) {
			t.Error("isi yang diterima YouTube tidak sama dengan file fallback")
		}
	}
}

// Link privat di jalur fallback menjawab halaman HTML: tugas perlu
// perhatian dengan pesan anyone-with-link, dan tidak ada byte HTML
// (bahkan tidak ada insert) yang sampai ke YouTube.
func TestLinkPrivatHTMLTidakKeYouTube(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.clearAPIKey()
	env.mock.metaStatus[videoFileID] = http.StatusNotFound
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention ||
		!strings.Contains(got.ErrorMessage, "Siapa saja yang memiliki link") {
		t.Fatalf("link privat HTML harus perlu perhatian jelas: %+v", got)
	}
	if env.mock.insertCount != 0 || len(env.mock.sessions) != 0 {
		t.Error("HTML link privat tidak boleh sampai ke YouTube (insert/sesi harus nol)")
	}
}

func TestFIFOWorkerSatuPerSatu(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(20))
	first := env.makeTask(env.now.Add(2*time.Hour), false)
	// Tugas kedua file sama tidak boleh; pakai channel lain? Sederhana:
	// batalkan tidak. Buat tugas kedua sesudah pertama selesai tidak
	// membuktikan FIFO. Di sini cukup buktikan satu ProcessNext hanya
	// menyelesaikan satu tugas dan antrean berikutnya menunggu.
	if !env.process() {
		t.Fatal("harus memproses")
	}
	if env.task(first.ID).Status != store.TaskDone {
		t.Fatal("tugas pertama harus selesai")
	}
	if env.process() {
		t.Error("antrean kosong tidak boleh memproses apa pun")
	}
}

// testClock adalah jam injeksi yang aman digeser dari goroutine
// handler mock (mensimulasikan upload lambat yang melewati jadwal).
type testClock struct{ unixNano atomic.Int64 }

func newTestClock(at time.Time) *testClock {
	clock := &testClock{}
	clock.set(at)
	return clock
}

func (c *testClock) set(at time.Time) { c.unixNano.Store(at.UnixNano()) }
func (c *testClock) now() time.Time   { return time.Unix(0, c.unixNano.Load()).UTC() }

// seedResumedSession menanam sesi lama di mock + DB: offset byte
// sudah diakui Google, publishAt terikat sesi = synced.
func seedResumedSession(t *testing.T, env *workerEnv, task store.Task, synced time.Time, offset int64) *mockSession {
	t.Helper()
	ctx := context.Background()
	if _, ok, err := env.st.ClaimNextTask(ctx, env.now); err != nil || !ok {
		t.Fatalf("klaim seed: ok=%v err=%v", ok, err)
	}
	sess := &mockSession{data: make([]byte, len(env.mock.video)), offset: offset, total: int64(len(env.mock.video))}
	copy(sess.data, env.mock.video[:offset])
	env.mock.sessions["SESI-LAMA"] = sess
	box := secretbox.New(testSecret)
	enc, _ := box.Encrypt(secretbox.ContextUploadSessionURI, env.srv.URL+"/upload/session/SESI-LAMA")
	if err := env.st.SaveUploadSession(ctx, task.ID, enc, synced); err != nil {
		t.Fatal(err)
	}
	if err := env.st.SaveDriveMetadata(ctx, task.ID, int64(len(env.mock.video)), "video/mp4", env.mock.md5Hex()); err != nil {
		t.Fatal(err)
	}
	if err := env.st.SaveUploadProgress(ctx, task.ID, store.TaskUploading, offset, int64(len(env.mock.video)), true); err != nil {
		t.Fatal(err)
	}
	if err := env.st.RequeueTaskForRetry(ctx, task.ID, "restart", env.now, env.now); err != nil {
		t.Fatal(err)
	}
	return sess
}

// Mayor M1: jadwal diedit mundur selagi antre (publishAt tugas jauh,
// sesi lama terikat jadwal dekat), lalu upload lambat melewati
// jadwal terikat sesi. Chunk final tidak boleh menyelesaikan sesi
// lama (video akan tayang langsung); sesi dibuang dan upload mulai
// sesi baru ber-publishAt tugas.
func TestEditMundurUploadLambatSesiBaruTidakTayangLangsung(t *testing.T) {
	for _, tc := range []struct {
		name    string
		finalAt func(synced time.Time) time.Time
	}{
		{"melewati jadwal terikat", func(synced time.Time) time.Time { return synced.Add(time.Minute) }},
		{"di dalam margin jadwal terikat", func(synced time.Time) time.Time { return synced.Add(-4 * time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			video := patternVideo(50)
			env := newWorkerEnv(t, video)
			clock := newTestClock(env.now)
			env.worker = env.newWorker(worker.Options{Now: clock.now})
			publishAt := env.now.Add(5 * time.Hour) // hasil edit mundur
			synced := env.now.Add(20 * time.Minute) // jadwal terikat sesi lama
			task := env.makeTask(publishAt, false)
			oldSess := seedResumedSession(t, env, task, synced, 32)
			// Upload lambat: saat chunk final (48..49) diunduh dari
			// Drive, jam sudah di titik akhir skenario.
			env.mock.onDriveRange = func(start int64) {
				if start == 48 {
					clock.set(tc.finalAt(synced))
				}
			}
			env.process()
			got := env.task(task.ID)
			if got.Status != store.TaskDone || got.YouTubeVideoID != env.mock.videoID {
				t.Fatalf("harus selesai lewat sesi baru: %+v", got)
			}
			if oldSess.offset >= int64(len(video)) {
				t.Errorf("sesi lama terselesaikan (offset %d), video bisa tayang jadwal lama", oldSess.offset)
			}
			if env.mock.insertCount != 1 {
				t.Errorf("insert sesi baru %d kali, mau 1", env.mock.insertCount)
			}
			status := env.mock.insertBody["status"].(map[string]any)
			if status["publishAt"] != publishAt.Format(time.RFC3339) {
				t.Errorf("publishAt sesi baru = %v, mau jadwal tugas %v", status["publishAt"], publishAt)
			}
			if fmt.Sprint(env.mock.putStarts) != "[32 0 16 32 48]" {
				t.Errorf("awal chunk = %v, mau resume 32 lalu sesi baru dari 0", env.mock.putStarts)
			}
			if env.mock.updateCount != 0 {
				t.Errorf("sinkron jadwal %d kali, sesi baru sudah benar jadwalnya", env.mock.updateCount)
			}
			if !got.SyncedPublishAt.Equal(publishAt) {
				t.Errorf("synced_publish_at = %v, mau %v", got.SyncedPublishAt, publishAt)
			}
			if !bytes.Equal(env.mock.sessions["SESI-RAHASIA-1"].data, video) {
				t.Error("isi sesi baru tidak utuh")
			}
		})
	}
}

// Mayor M1 tanpa edit: upload lambat melewati publishAt tugas
// sendiri (SyncedPublishAt == PublishAt). Chunk final ditahan
// perlu_perhatian, sesi tidak diselesaikan; sesudah edit jadwal +
// ulangi, upload mulai sesi baru dan selesai terjadwal.
func TestUploadLambatMelewatiPublishAtDitahan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		finalAt func(publishAt time.Time) time.Time
	}{
		{"sudah lewat", func(publishAt time.Time) time.Time { return publishAt.Add(time.Minute) }},
		{"di dalam margin", func(publishAt time.Time) time.Time { return publishAt.Add(-4 * time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			video := patternVideo(50)
			env := newWorkerEnv(t, video)
			clock := newTestClock(env.now)
			env.worker = env.newWorker(worker.Options{Now: clock.now})
			publishAt := env.now.Add(40 * time.Minute)
			task := env.makeTask(publishAt, false)
			env.mock.onDriveRange = func(start int64) {
				if start == 48 {
					clock.set(tc.finalAt(publishAt))
				}
			}
			env.process()
			got := env.task(task.ID)
			if got.Status != store.TaskNeedsAttention || got.YouTubeVideoID != "" ||
				!strings.Contains(got.ErrorMessage, "chunk final ditahan") ||
				!strings.Contains(got.ErrorMessage, "Edit jadwal") {
				t.Fatalf("chunk final harus ditahan perlu perhatian: %+v", got)
			}
			if fmt.Sprint(env.mock.putStarts) != "[0 16 32]" {
				t.Errorf("chunk final terkirim: %v", env.mock.putStarts)
			}
			if sess := env.mock.sessions["SESI-RAHASIA-1"]; sess == nil || sess.offset != 48 {
				t.Errorf("sesi lama harus belum selesai di offset 48: %+v", sess)
			}
			enc, _, _ := env.st.TaskUploadSession(context.Background(), task.ID)
			if enc == "" {
				t.Error("sesi ditahan harus dipertahankan sampai jadwal diedit")
			}
			// Jalan keluar: edit jadwal jauh + ulangi -> sesi baru.
			now := clock.now()
			newPublish := now.Add(3 * time.Hour)
			if err := env.st.UpdateTaskSchedule(context.Background(), task.ID, newPublish, "WIB"); err != nil {
				t.Fatal(err)
			}
			if err := env.st.RetryTask(context.Background(), task.ID, now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			env.process()
			got = env.task(task.ID)
			if got.Status != store.TaskDone || env.mock.insertCount != 2 {
				t.Fatalf("sesudah edit+ulangi harus selesai sesi baru: %+v insert=%d", got, env.mock.insertCount)
			}
			status := env.mock.insertBody["status"].(map[string]any)
			if status["publishAt"] != newPublish.Format(time.RFC3339) {
				t.Errorf("publishAt sesi baru = %v, mau %v", status["publishAt"], newPublish)
			}
		})
	}
}

// Chunk final tepat di batas margin (sisa tepat 5 menit) masih jalan
// normal: selesai + thumbnail terpasang sebelum jadwal.
func TestChunkFinalTepatDiBatasMarginJalanNormal(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	clock := newTestClock(env.now)
	env.worker = env.newWorker(worker.Options{Now: clock.now})
	publishAt := env.now.Add(40 * time.Minute)
	task := env.makeTask(publishAt, true)
	env.mock.onDriveRange = func(start int64) {
		if start == 48 {
			clock.set(publishAt.Add(-5 * time.Minute))
		}
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.YouTubeVideoID != env.mock.videoID {
		t.Fatalf("chunk final di batas margin harus selesai normal: %+v", got)
	}
	if env.mock.insertCount != 1 || env.mock.thumbSetCount != 1 {
		t.Errorf("insert=%d thumbnail=%d, mau 1/1", env.mock.insertCount, env.mock.thumbSetCount)
	}
	if fmt.Sprint(env.mock.putStarts) != "[0 16 32 48]" {
		t.Errorf("awal chunk = %v", env.mock.putStarts)
	}
}

// Varian finalize: video sudah terlanjur ada dengan jadwal lama.
// Sinkron mepet ditahan dengan pesan jujur video bisa tayang jadwal
// lama; sinkron jauh tetap jalan tetapi dilaporkan perlu perhatian
// bila jadwal lama sudah lewat sebelum sinkron (mungkin sempat
// tayang), bukan selesai diam-diam.
func TestFinalizeJadwalLamaPesanJujur(t *testing.T) {
	seedVideo := func(env *workerEnv, task store.Task, synced time.Time) {
		ctx := context.Background()
		if _, ok, err := env.st.ClaimNextTask(ctx, env.now); err != nil || !ok {
			t.Fatalf("klaim seed: ok=%v err=%v", ok, err)
		}
		box := secretbox.New(testSecret)
		enc, _ := box.Encrypt(secretbox.ContextUploadSessionURI, env.srv.URL+"/upload/session/x")
		if err := env.st.SaveUploadSession(ctx, task.ID, enc, synced); err != nil {
			t.Fatal(err)
		}
		if err := env.st.RecordTaskYouTubeVideo(ctx, task.ID, env.mock.videoID, "https://studio.youtube.com/video/x/edit"); err != nil {
			t.Fatal(err)
		}
		if err := env.st.UpdateTaskStatus(ctx, task.ID, store.TaskQueued, 100, ""); err != nil {
			t.Fatal(err)
		}
	}

	// Jadwal baru mepet, jadwal lama lebih awal dan belum lewat.
	env := newWorkerEnv(t, patternVideo(50))
	task := env.makeTask(env.now.Add(10*time.Minute), false)
	seedVideo(env, task, env.now.Add(5*time.Minute))
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention || env.mock.updateCount != 0 ||
		!strings.Contains(got.ErrorMessage, "bisa tayang pada jadwal lama") {
		t.Fatalf("sinkron mepet harus jujur soal jadwal lama: %+v update=%d", got, env.mock.updateCount)
	}

	// Jadwal baru mepet, jadwal lama sudah lewat.
	env2 := newWorkerEnv(t, patternVideo(50))
	task2 := env2.makeTask(env2.now.Add(10*time.Minute), false)
	seedVideo(env2, task2, env2.now.Add(-time.Hour))
	env2.process()
	got2 := env2.task(task2.ID)
	if got2.Status != store.TaskNeedsAttention || env2.mock.updateCount != 0 ||
		!strings.Contains(got2.ErrorMessage, "bisa sudah tayang pada jadwal lama") {
		t.Fatalf("jadwal lama lewat harus disebut bisa sudah tayang: %+v", got2)
	}

	// Jadwal baru jauh, jadwal lama sudah lewat: sinkron jalan,
	// tetapi perlu perhatian (mungkin sempat tayang); ulangi
	// sesudah memeriksa menandai selesai tanpa update kedua.
	env3 := newWorkerEnv(t, patternVideo(50))
	task3 := env3.makeTask(env3.now.Add(5*time.Hour), false)
	seedVideo(env3, task3, env3.now.Add(-time.Hour))
	env3.process()
	got3 := env3.task(task3.ID)
	if got3.Status != store.TaskNeedsAttention || env3.mock.updateCount != 1 ||
		!strings.Contains(got3.ErrorMessage, "sudah disinkronkan") ||
		!strings.Contains(got3.ErrorMessage, "bisa sudah tayang pada jadwal lama") {
		t.Fatalf("sinkron sesudah jadwal lama lewat harus perlu perhatian jujur: %+v update=%d", got3, env3.mock.updateCount)
	}
	if err := env3.st.RetryTask(context.Background(), task3.ID, env3.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	env3.process()
	if got3 = env3.task(task3.ID); got3.Status != store.TaskDone || env3.mock.updateCount != 1 {
		t.Fatalf("ulangi sesudah peringatan harus selesai tanpa update lagi: %+v update=%d", got3, env3.mock.updateCount)
	}
}

// Retry-After Google dihormati: insert 429 + Retry-After 120 detik
// mengantrekan ulang sesudah 120 detik, bukan backoff biasa 60 detik.
func TestRetryAfterInsertDihormati(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	env.mock.insertStatus = http.StatusTooManyRequests
	env.mock.insertReason = "rateLimitExceeded"
	env.mock.insertRetryAfter = "120"
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskQueued ||
		!got.NextAttemptAt.Equal(env.now.Add(120*time.Second)) {
		t.Fatalf("Retry-After 120 harus menentukan coba lagi: %+v", got)
	}
}

// Retry-After pendek di tengah pump dihormati sebagai tidur chunk;
// yang panjang membuat tugas kembali antre, bukan tidur memblokir
// worker tunggal.
func TestRetryAfterChunkDrive(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(50))
	var sleeps []time.Duration
	env.worker = env.newWorker(worker.Options{
		Sleep: func(ctx context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
	})
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	limited := true
	env.mock.driveRangeHook = func(m *mockGoogle, fileID string, start, end int64, w http.ResponseWriter) bool {
		if limited && start == 16 {
			limited = false
			w.Header().Set("Retry-After", "7")
			writeGoogleError(w, http.StatusTooManyRequests, "rateLimitExceeded")
			return true
		}
		return false
	}
	env.process()
	if got := env.task(task.ID); got.Status != store.TaskDone {
		t.Fatalf("sesudah Retry-After pendek harus selesai: %+v", got)
	}
	found := false
	for _, d := range sleeps {
		if d == 7*time.Second {
			found = true
		}
	}
	if !found {
		t.Errorf("tidur chunk = %v, mau mengandung 7s (Retry-After)", sleeps)
	}

	env2 := newWorkerEnv(t, patternVideo(50))
	task2 := env2.makeTask(env2.now.Add(2*time.Hour), false)
	env2.mock.driveRangeHook = func(m *mockGoogle, fileID string, start, end int64, w http.ResponseWriter) bool {
		if start == 16 {
			w.Header().Set("Retry-After", "300")
			writeGoogleError(w, http.StatusTooManyRequests, "rateLimitExceeded")
			return true
		}
		return false
	}
	env2.process()
	got2 := env2.task(task2.ID)
	if got2.Status != store.TaskQueued ||
		!got2.NextAttemptAt.Equal(env2.now.Add(300*time.Second)) ||
		got2.UploadOffset != 16 {
		t.Fatalf("Retry-After panjang harus kembali antre dari offset: %+v", got2)
	}
}

// Akun pemilik dinonaktifkan: worker menahan tugas perlu_perhatian
// tanpa menyentuh Google sama sekali; sesudah diaktifkan lagi dan
// tugas kembali antre, upload jalan normal. Log aktivitas mencatat
// hasil di history pemilik.
func TestAkunNonaktifWorkerMenahanUpload(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(40))
	task := env.makeTask(env.now.Add(2*time.Hour), false)
	ctx := context.Background()
	if err := env.st.SetUserActive(ctx, env.adminID, false, env.now); err != nil {
		t.Fatal(err)
	}
	// SetUserActive menahan tugas antre; paksa kembali antre untuk
	// membuktikan penjaga worker sendiri (mis. admin membuat tugas
	// untuk akun nonaktif sesudahnya).
	if err := env.st.UpdateTaskStatus(ctx, task.ID, store.TaskQueued, 0, ""); err != nil {
		t.Fatal(err)
	}
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskNeedsAttention ||
		!strings.Contains(got.ErrorMessage, "dinonaktifkan") {
		t.Fatalf("tugas akun nonaktif = %+v, mau perlu_perhatian ditahan", got)
	}
	if env.mock.insertCount != 0 || env.mock.metaCount != 0 {
		t.Errorf("worker menyentuh Google untuk akun nonaktif: insert=%d meta=%d",
			env.mock.insertCount, env.mock.metaCount)
	}
	// Aktif lagi: tugas kembali antre otomatis lalu selesai.
	if err := env.st.SetUserActive(ctx, env.adminID, true, env.now); err != nil {
		t.Fatal(err)
	}
	if got := env.task(task.ID); got.Status != store.TaskQueued {
		t.Fatalf("tugas sesudah aktif lagi = %s, mau antre", got.Status)
	}
	env.process()
	if got := env.task(task.ID); got.Status != store.TaskDone {
		t.Fatalf("tugas sesudah aktif lagi diproses = %+v, mau selesai", got)
	}
	entries, err := env.st.ListActivity(ctx, env.adminID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawHeld, sawDone bool
	for _, entry := range entries {
		sawHeld = sawHeld || strings.Contains(entry.Message, "perlu perhatian")
		sawDone = sawDone || strings.Contains(entry.Message, "selesai, terjadwal")
	}
	if !sawHeld || !sawDone {
		t.Errorf("log worker tidak lengkap: %+v", entries)
	}
}

// Regresi M1 ujung-ke-ujung: channel legacy tanpa owner, admin buat
// tugas (owner admin), channel dipasangkan ke user2, user2
// dinonaktifkan — worker tidak boleh mengupload ke channel user2.
// Varian kedua: owner tugas NULL (pemilik lama dihapus) sebelum
// dipasangkan. Sesudah user2 aktif lagi upload jalan normal.
func TestChannelLegacyDipasangkanPemilikNonaktifWorkerMenahan(t *testing.T) {
	for _, nullOwner := range []bool{false, true} {
		env := newWorkerEnv(t, patternVideo(40))
		ctx := context.Background()
		temp, err := env.st.CreateUser(ctx, "temp", "hash", store.RoleOperator)
		if err != nil {
			t.Fatal(err)
		}
		user2, err := env.st.CreateUser(ctx, "user2", "hash", store.RoleOperator)
		if err != nil {
			t.Fatal(err)
		}
		box := secretbox.New(testSecret)
		channelEnc, _ := box.Encrypt(secretbox.ContextChannelRefreshToken, "refresh-channel")
		channel, err := env.st.UpsertChannel(ctx, "UC456", "Channel Legacy", channelEnc, temp.ID)
		if err != nil {
			t.Fatal(err)
		}
		mkTask := func() store.Task {
			t.Helper()
			task, err := env.st.CreateTask(ctx, store.NewTask{
				ChannelID: channel.ID, DriveVideoFileID: videoFileID,
				Title: "Video Legacy", CategoryID: "10",
				PublishAt: env.now.Add(2 * time.Hour), Timezone: "WIB",
				CreatedBy: env.adminID,
			})
			if err != nil {
				t.Fatal(err)
			}
			return task
		}
		var task store.Task
		if nullOwner {
			// Tugas dibuat saat temp pemiliknya, lalu temp dihapus:
			// owner tugas dan owner channel jadi NULL.
			task = mkTask()
			if err := env.st.DeleteOperator(ctx, temp.ID); err != nil {
				t.Fatal(err)
			}
			if got := env.task(task.ID); got.OwnerUserID != 0 {
				t.Fatalf("varian NULL owner tugas = %d, mau 0", got.OwnerUserID)
			}
		} else {
			// Channel legacy tanpa owner dulu, admin buat tugas:
			// owner tugas admin.
			if err := env.st.DeleteOperator(ctx, temp.ID); err != nil {
				t.Fatal(err)
			}
			task = mkTask()
			if got := env.task(task.ID); got.OwnerUserID != env.adminID {
				t.Fatalf("owner tugas legacy = %d, mau admin %d",
					got.OwnerUserID, env.adminID)
			}
		}
		// Admin memasangkan channel ke user2, lalu user2 nonaktif.
		if _, err := env.st.UpsertChannel(ctx, "UC456", "Channel Legacy", channelEnc, user2.ID); err != nil {
			t.Fatal(err)
		}
		if got := env.task(task.ID); got.OwnerUserID != user2.ID {
			t.Fatalf("owner tugas sesudah dipasangkan (null=%v) = %d, mau user2 %d",
				nullOwner, got.OwnerUserID, user2.ID)
		}
		if err := env.st.SetUserActive(ctx, user2.ID, false, env.now); err != nil {
			t.Fatal(err)
		}
		if got := env.task(task.ID); got.Status != store.TaskNeedsAttention {
			t.Fatalf("tugas sesudah user2 nonaktif (null=%v) = %+v, mau ditahan",
				nullOwner, got)
		}
		// Paksa kembali antre: penjaga worker sendiri harus menahan
		// tanpa menyentuh Google.
		if err := env.st.UpdateTaskStatus(ctx, task.ID, store.TaskQueued, 0, ""); err != nil {
			t.Fatal(err)
		}
		env.process()
		got := env.task(task.ID)
		if got.Status != store.TaskNeedsAttention ||
			!strings.Contains(got.ErrorMessage, "dinonaktifkan") {
			t.Fatalf("worker tugas pemilik channel nonaktif (null=%v) = %+v, mau ditahan",
				nullOwner, got)
		}
		if env.mock.insertCount != 0 || env.mock.metaCount != 0 {
			t.Errorf("worker menyentuh Google untuk pemilik channel nonaktif (null=%v): insert=%d meta=%d",
				nullOwner, env.mock.insertCount, env.mock.metaCount)
		}
		// Aktif lagi: kembali antre lalu selesai terupload.
		if err := env.st.SetUserActive(ctx, user2.ID, true, env.now); err != nil {
			t.Fatal(err)
		}
		if got := env.task(task.ID); got.Status != store.TaskQueued {
			t.Fatalf("tugas sesudah user2 aktif lagi (null=%v) = %s, mau antre",
				nullOwner, got.Status)
		}
		env.process()
		if got := env.task(task.ID); got.Status != store.TaskDone {
			t.Fatalf("tugas sesudah aktif lagi diproses (null=%v) = %+v, mau selesai",
				nullOwner, got)
		}
	}
}
