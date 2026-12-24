package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

func TestKlaimFIFOAtomikDanNextAttempt(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	now := time.Now()

	first, err := seed.st.CreateTask(ctx, seed.newTask("filePertama12345"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := seed.st.CreateTask(ctx, seed.newTask("fileKedua1234567"))
	if err != nil {
		t.Fatal(err)
	}

	claimed, ok, err := seed.st.ClaimNextTask(ctx, now)
	if err != nil || !ok || claimed.ID != first.ID {
		t.Fatalf("klaim pertama = %+v ok=%v err=%v, mau tugas %d", claimed, ok, err, first.ID)
	}
	if claimed.Status != store.TaskFetching || claimed.Attempts != 1 || claimed.StartedAt.IsZero() {
		t.Errorf("sesudah klaim = %+v", claimed)
	}
	// Kembalikan dengan next_attempt di masa depan: tugas kedua yang
	// diklaim berikutnya, bukan yang pertama lagi.
	if err := seed.st.RequeueTaskForRetry(ctx, first.ID, "jaringan putus", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err = seed.st.ClaimNextTask(ctx, now)
	if err != nil || !ok || claimed.ID != second.ID {
		t.Fatalf("klaim kedua = %+v ok=%v err=%v, mau tugas %d", claimed, ok, err, second.ID)
	}
	if _, ok, err = seed.st.ClaimNextTask(ctx, now); err != nil || ok {
		t.Errorf("tidak boleh ada klaim ketiga sekarang, ok=%v err=%v", ok, err)
	}
	// Sesudah waktunya tiba, tugas pertama bisa diklaim lagi.
	if err := seed.st.MarkTaskDone(ctx, second.ID, now); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err = seed.st.ClaimNextTask(ctx, now.Add(2*time.Hour))
	if err != nil || !ok || claimed.ID != first.ID || claimed.Attempts != 2 {
		t.Errorf("klaim sesudah backoff = %+v ok=%v err=%v", claimed, ok, err)
	}
}

func TestKlaimBersamaanTidakDobel(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileSatu12345678")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok, err := seed.st.ClaimNextTask(ctx, time.Now())
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	wg.Wait()
	close(results)
	claimed := 0
	for ok := range results {
		if ok {
			claimed++
		}
	}
	if claimed != 1 {
		t.Errorf("klaim bersamaan berhasil %d kali, mau tepat 1", claimed)
	}
}

func TestReconcileDanTransisiTerjaga(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	now := time.Now()
	task, err := seed.st.CreateTask(ctx, seed.newTask("fileRestart12345"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := seed.st.ClaimNextTask(ctx, now); err != nil || !ok {
		t.Fatalf("klaim: ok=%v err=%v", ok, err)
	}
	if err := seed.st.SaveUploadSession(ctx, task.ID, "v1.sesi-terenkripsi", task.PublishAt); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.SaveUploadProgress(ctx, task.ID, store.TaskUploading, 40, 100, true); err != nil {
		t.Fatal(err)
	}
	// Restart: tugas proses kembali antre, sesi+offset dipertahankan.
	n, err := seed.st.ReconcileProcessingTasks(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("reconcile n=%d err=%v", n, err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskQueued || got.UploadOffset != 40 || got.ProgressPercent != 40 {
		t.Errorf("sesudah reconcile = %+v", got)
	}
	enc, offset, err := seed.st.TaskUploadSession(ctx, task.ID)
	if err != nil || enc != "v1.sesi-terenkripsi" || offset != 40 {
		t.Errorf("sesi sesudah reconcile = %q offset %d err %v", enc, offset, err)
	}
	// Kemajuan mereset attempts.
	if got.Attempts != 0 {
		t.Errorf("attempts sesudah offset maju = %d, mau 0", got.Attempts)
	}

	// Batal saat mengupload boleh; tulisan worker sesudahnya ditolak.
	if _, ok, err := seed.st.ClaimNextTask(ctx, now); err != nil || !ok {
		t.Fatalf("klaim ulang: ok=%v err=%v", ok, err)
	}
	if err := seed.st.CancelTask(ctx, task.ID); err != nil {
		t.Fatalf("batal saat proses harus boleh: %v", err)
	}
	if err := seed.st.MarkTaskDone(ctx, task.ID, now); !errors.Is(err, store.ErrTaskState) {
		t.Errorf("MarkTaskDone sesudah batal harus ErrTaskState, dapat %v", err)
	}
	if err := seed.st.SaveUploadProgress(ctx, task.ID, store.TaskUploading, 50, 100, true); !errors.Is(err, store.ErrTaskState) {
		t.Errorf("progress sesudah batal harus ErrTaskState, dapat %v", err)
	}
	got, _ = seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskCancelled || got.FinishedAt.IsZero() {
		t.Errorf("sesudah batal = %+v", got)
	}
	enc, _, _ = seed.st.TaskUploadSession(ctx, task.ID)
	if enc != "" {
		t.Errorf("URI sesi harus dihapus saat batal, masih %q", enc)
	}
}

func TestCatatVideoSesudahBatalJadiPerluPerhatian(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	task, err := seed.st.CreateTask(ctx, seed.newTask("fileBalapan12345"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := seed.st.ClaimNextTask(ctx, time.Now()); err != nil || !ok {
		t.Fatalf("klaim: ok=%v err=%v", ok, err)
	}
	if err := seed.st.CancelTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	// Chunk final ternyata berhasil di Google tepat sebelum batal.
	if err := seed.st.RecordTaskYouTubeVideo(ctx, task.ID, "videoBalapan1",
		"https://studio.youtube.com/video/videoBalapan1/edit"); err != nil {
		t.Fatal(err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskNeedsAttention || got.YouTubeVideoID != "videoBalapan1" ||
		got.ProgressPercent != 100 || got.ErrorMessage == "" {
		t.Errorf("video sesudah batal = %+v", got)
	}
	// Duplikat file yang sama tetap ditolak (perlu_perhatian aktif).
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileBalapan12345")); !errors.Is(err, store.ErrDuplicateTask) {
		t.Errorf("duplikat sesudah balapan harus ditolak, dapat %v", err)
	}
}

func TestUlangiMeresetAttempts(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	now := time.Now()
	in := seed.newTask("fileUlangi123456")
	in.PublishAt = now.Add(3 * time.Hour).UTC().Truncate(time.Second)
	task, err := seed.st.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// PublishAt seed 2026-12-24; RetryTask butuh earliest <= publish.
	if _, ok, err := seed.st.ClaimNextTask(ctx, now); err != nil || !ok {
		t.Fatalf("klaim: ok=%v err=%v", ok, err)
	}
	if err := seed.st.MarkTaskFailed(ctx, task.ID, "gagal", now); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.RetryTask(ctx, task.ID, now); err != nil {
		t.Fatal(err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskQueued || got.Attempts != 0 || !got.NextAttemptAt.IsZero() || !got.FinishedAt.IsZero() {
		t.Errorf("sesudah ulangi = %+v", got)
	}
}
