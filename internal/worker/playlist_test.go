package worker_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

func (env *workerEnv) makePlaylistTask(mode, playlistID, title, privacy string) store.Task {
	env.t.Helper()
	task, err := env.st.CreateTask(context.Background(), store.NewTask{
		ChannelID:        env.channelID,
		DriveVideoFileID: videoFileID,
		Title:            "Video Playlist",
		CategoryID:       "10",
		PublishAt:        env.now.Add(2 * time.Hour),
		Timezone:         "WIB",
		CreatedBy:        env.adminID,
		PlaylistMode:     mode,
		PlaylistID:       playlistID,
		PlaylistTitle:    title,
		PlaylistPrivacy:  privacy,
	})
	if err != nil {
		env.t.Fatal(err)
	}
	return task
}

func TestPlaylistExistingMasukSesudahUpload(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(64))
	task := env.makePlaylistTask("existing", "PLlama", "Santai", "")
	if !env.process() {
		t.Fatal("tugas harus diproses")
	}
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.PlaylistStatus != "done" ||
		env.mock.playlistAddCount != 1 ||
		!env.mock.playlistItems["PLlama"][env.mock.videoID] {
		t.Fatalf("tugas = %+v add=%d items=%v", got, env.mock.playlistAddCount, env.mock.playlistItems)
	}
}

func TestPlaylistBaruDibuatLaluVideoMasuk(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(64))
	task := env.makePlaylistTask("new", "", "Playlist Baru", "public")
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.PlaylistStatus != "done" ||
		got.PlaylistID != "PLbaru1" || env.mock.playlistCreateCount != 1 ||
		env.mock.playlistAddCount != 1 {
		t.Fatalf("tugas = %+v create=%d add=%d", got, env.mock.playlistCreateCount, env.mock.playlistAddCount)
	}
}

func TestPlaylistGagalVideoTetapSelesaiDanRetryTidakDobel(t *testing.T) {
	env := newWorkerEnv(t, patternVideo(64))
	env.mock.playlistAddFail = true
	task := env.makePlaylistTask("new", "", "Playlist Baru", "public")
	env.process()
	got := env.task(task.ID)
	if got.Status != store.TaskDone || got.YouTubeVideoID == "" ||
		got.PlaylistStatus != "failed" || got.PlaylistID != "PLbaru1" ||
		!strings.Contains(got.PlaylistError, "gagal masuk playlist") {
		t.Fatalf("playlist gagal harus tugas selesai + catatan: %+v", got)
	}
	if env.mock.playlistCreateCount != 1 {
		t.Fatalf("create = %d", env.mock.playlistCreateCount)
	}
	// Ulangi manual: playlist yang sama dipakai, tidak buat dobel,
	// video tidak diupload ulang.
	env.mock.playlistAddFail = false
	insertBefore := env.mock.insertCount
	if err := env.st.RetryTask(context.Background(), task.ID, env.now); err != nil {
		t.Fatal(err)
	}
	env.process()
	got = env.task(task.ID)
	if got.Status != store.TaskDone || got.PlaylistStatus != "done" ||
		env.mock.playlistCreateCount != 1 || env.mock.playlistAddCount != 1 ||
		env.mock.insertCount != insertBefore {
		t.Fatalf("retry playlist = %+v create=%d add=%d insert=%d",
			got, env.mock.playlistCreateCount, env.mock.playlistAddCount, env.mock.insertCount)
	}
	// Retry lagi tidak mungkin (sudah done), dan contains mencegah
	// insert item dobel bila worker jalan lagi untuk tugas ini.
	if err := env.st.RetryTask(context.Background(), task.ID, env.now); err == nil {
		t.Error("tugas selesai playlist done tidak boleh diulangi")
	}
}
