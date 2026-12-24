package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

type taskSeed struct {
	st      *store.Store
	admin   store.User
	channel store.Channel
}

func seedTaskStore(t *testing.T) taskSeed {
	t.Helper()
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	channel, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	return taskSeed{st: st, admin: admin, channel: channel}
}

func (seed taskSeed) newTask(fileID string) store.NewTask {
	return store.NewTask{
		ChannelID:         seed.channel.ID,
		DriveVideoFileID:  fileID,
		Title:             "Video " + fileID,
		Tags:              []string{"musik", "santai"},
		CategoryID:        "10",
		ContainsSynthetic: true,
		PublishAt:         time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
		Timezone:          "WIB",
		CreatedBy:         seed.admin.ID,
	}
}

func TestBuatTugasDanDuplikatAktifDitolak(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()

	task, err := seed.st.CreateTask(ctx, seed.newTask("fileVideo123456"))
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != store.TaskQueued || task.ProgressPercent != 0 ||
		task.CreatedByUsername != "admin" || len(task.Tags) != 2 ||
		!task.ContainsSynthetic || task.MadeForKids {
		t.Errorf("tugas baru = %+v", task)
	}
	if !task.PublishAt.Equal(time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("publish_at = %v", task.PublishAt)
	}

	// File + channel sama selagi antre: ditolak.
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileVideo123456")); !errors.Is(err, store.ErrDuplicateTask) {
		t.Fatalf("duplikat antre harus ErrDuplicateTask, dapat %v", err)
	}
	// File sama di channel lain boleh.
	otherUser, err := seed.st.CreateUser(ctx, "operator2", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	other, err := seed.st.UpsertChannel(ctx, "UC999", "Channel Dua", "", "v1.token", otherUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	in := seed.newTask("fileVideo123456")
	in.ChannelID = other.ID
	if _, err := seed.st.CreateTask(ctx, in); err != nil {
		t.Errorf("file sama channel lain harus boleh: %v", err)
	}
}

func TestDuplikatSesudahBatalDanGagalBolehLagiSelesaiTidak(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()

	// Dibatalkan -> boleh buat ulang.
	task, err := seed.st.CreateTask(ctx, seed.newTask("fileBatal123456"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.CancelTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileBatal123456")); err != nil {
		t.Errorf("sesudah batal harus boleh buat ulang: %v", err)
	}

	// Gagal -> boleh buat ulang.
	failed, err := seed.st.CreateTask(ctx, seed.newTask("fileGagal123456"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskStatus(ctx, failed.ID, store.TaskFailed, 40, "jaringan putus"); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileGagal123456")); err != nil {
		t.Errorf("sesudah gagal harus boleh buat ulang: %v", err)
	}

	// Selesai dan perlu_perhatian tetap memblokir duplikat.
	for _, status := range []string{store.TaskDone, store.TaskNeedsAttention, store.TaskUploading} {
		fileID := "file" + status + "123456"
		done, err := seed.st.CreateTask(ctx, seed.newTask(fileID))
		if err != nil {
			t.Fatal(err)
		}
		if err := seed.st.UpdateTaskStatus(ctx, done.ID, status, 100, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := seed.st.CreateTask(ctx, seed.newTask(fileID)); !errors.Is(err, store.ErrDuplicateTask) {
			t.Errorf("duplikat status %s harus ditolak, dapat %v", status, err)
		}
	}
}

func TestTransisiTugasHanyaSebelumUpload(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	task, err := seed.st.CreateTask(ctx, seed.newTask("fileTransisi123"))
	if err != nil {
		t.Fatal(err)
	}

	// Antre: edit jadwal boleh, ulangi tidak.
	newTime := time.Date(2026, 12, 25, 1, 0, 0, 0, time.UTC)
	if err := seed.st.UpdateTaskSchedule(ctx, task.ID, newTime, "WITA"); err != nil {
		t.Fatal(err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if !got.PublishAt.Equal(newTime) || got.Timezone != "WITA" {
		t.Errorf("jadwal sesudah edit = %v %s", got.PublishAt, got.Timezone)
	}
	if err := seed.st.RetryTask(ctx, task.ID, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)); !errors.Is(err, store.ErrTaskState) {
		t.Errorf("ulangi tugas antre harus ErrTaskState, dapat %v", err)
	}

	// Sedang diupload worker: edit jadwal ditolak, tetapi batal boleh
	// (Task 4: worker berhenti bersih di batas chunk selama video
	// belum ada di YouTube).
	if err := seed.st.UpdateTaskStatus(ctx, task.ID, store.TaskUploading, 55, ""); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskSchedule(ctx, task.ID, newTime, "WIB"); !errors.Is(err, store.ErrTaskState) {
		t.Errorf("edit jadwal saat mengupload harus ErrTaskState, dapat %v", err)
	}
	if err := seed.st.CancelTask(ctx, task.ID); err != nil {
		t.Errorf("batal saat mengupload harus boleh: %v", err)
	}
	got, _ = seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskCancelled {
		t.Errorf("sesudah batal saat upload = %+v", got)
	}
	// Tugas baru untuk sisa pengujian transisi gagal/ulangi di bawah.
	task, err = seed.st.CreateTask(ctx, seed.newTask("fileTransisi12345"))
	if err != nil {
		t.Fatal(err)
	}

	// Gagal: ulangi kembali antre, progress + error dibersihkan.
	if err := seed.st.UpdateTaskStatus(ctx, task.ID, store.TaskFailed, 55, "putus"); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.RetryTask(ctx, task.ID, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	got, _ = seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskQueued || got.ProgressPercent != 0 || got.ErrorMessage != "" {
		t.Errorf("sesudah ulangi = %+v", got)
	}
}

func TestUlangiMenabrakDuplikatAktif(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	failed, err := seed.st.CreateTask(ctx, seed.newTask("fileTabrak12345"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskStatus(ctx, failed.ID, store.TaskFailed, 10, "gagal"); err != nil {
		t.Fatal(err)
	}
	// File yang sama dibuatkan tugas baru selagi yang lama gagal.
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileTabrak12345")); err != nil {
		t.Fatal(err)
	}
	// Mengantrekan yang lama lagi sekarang menabrak indeks unik.
	if err := seed.st.RetryTask(ctx, failed.ID, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)); !errors.Is(err, store.ErrDuplicateTask) {
		t.Fatalf("ulangi menabrak duplikat harus ErrDuplicateTask, dapat %v", err)
	}
}

func TestListTasksScopeDanUrutan(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	operator, err := seed.st.CreateUser(ctx, "operator", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}

	later := seed.newTask("fileNanti123456")
	later.PublishAt = time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	if _, err := seed.st.CreateTask(ctx, later); err != nil {
		t.Fatal(err)
	}
	sooner := seed.newTask("fileDulu1234567")
	sooner.CreatedBy = operator.ID
	sooner.PublishAt = time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC)
	if _, err := seed.st.CreateTask(ctx, sooner); err != nil {
		t.Fatal(err)
	}
	doneIn := seed.newTask("fileSelesai1234")
	doneIn.PublishAt = time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	done, err := seed.st.CreateTask(ctx, doneIn)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskStatus(ctx, done.ID, store.TaskDone, 100, ""); err != nil {
		t.Fatal(err)
	}

	all, err := seed.st.ListTasks(ctx, store.TaskFilter{})
	if err != nil || len(all) != 3 {
		t.Fatalf("ListTasks semua = %d, %v", len(all), err)
	}
	// Antre menurut jadwal dulu (24 lalu 26), selesai terakhir walau
	// jadwalnya paling awal.
	if all[0].DriveVideoFileID != "fileDulu1234567" ||
		all[1].DriveVideoFileID != "fileNanti123456" ||
		all[2].DriveVideoFileID != "fileSelesai1234" {
		t.Errorf("urutan = %s, %s, %s", all[0].DriveVideoFileID, all[1].DriveVideoFileID, all[2].DriveVideoFileID)
	}

	// History mengikuti pemilik channel (admin), bukan pembuat:
	// tugas buatan operator di channel admin masuk history admin.
	mine, err := seed.st.ListTasks(ctx, store.TaskFilter{OwnerUserID: seed.admin.ID})
	if err != nil || len(mine) != 3 {
		t.Errorf("ListTasks pemilik channel = %d, %v; mau 3", len(mine), err)
	}
	none, err := seed.st.ListTasks(ctx, store.TaskFilter{OwnerUserID: operator.ID})
	if err != nil || len(none) != 0 {
		t.Errorf("ListTasks operator tanpa channel = %d, %v; mau 0", len(none), err)
	}
}

func TestPutusChannelTandaiTugasAntrePerluPerhatian(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	task, err := seed.st.CreateTask(ctx, seed.newTask("filePutus123456"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.DeleteChannel(ctx, seed.channel.ID); err != nil {
		t.Fatal(err)
	}
	got, err := seed.st.TaskByID(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.TaskNeedsAttention || got.ChannelID != 0 ||
		got.ChannelTitle != "Channel Satu" || got.ErrorMessage == "" {
		t.Errorf("sesudah channel diputus = %+v", got)
	}

}

// M1: duplikat tidak boleh hilang sesudah channel putus + taut ulang.
func TestDuplikatTetapDitolakSesudahPutusTautUlangChannel(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()

	task, err := seed.st.CreateTask(ctx, seed.newTask("fileSelesaiPutus1"))
	if err != nil {
		t.Fatal(err)
	}
	if task.YouTubeChannelID != "UC123" {
		t.Fatalf("snapshot identitas tidak terisi: %+v", task)
	}
	if err := seed.st.UpdateTaskStatus(ctx, task.ID, store.TaskDone, 100, ""); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.DeleteChannel(ctx, seed.channel.ID); err != nil {
		t.Fatal(err)
	}
	// Taut ulang channel yang sama: baris channel baru.
	relinked, err := seed.st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token-baru", seed.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	in := seed.newTask("fileSelesaiPutus1")
	in.ChannelID = relinked.ID
	if _, err := seed.st.CreateTask(ctx, in); !errors.Is(err, store.ErrDuplicateTask) {
		t.Fatalf("duplikat sesudah putus+taut ulang harus ditolak, dapat %v", err)
	}
	// Riwayat selesai tidak disambung ke baris baru, snapshot tetap ada.
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.ChannelID != 0 || got.YouTubeChannelID != "UC123" || got.Status != store.TaskDone {
		t.Errorf("riwayat selesai berubah: %+v", got)
	}
}

// M2: kelayakan buat/ulangi ditegakkan atomik di store.
func TestBuatDanUlangiAtomikVsPutusTautan(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	earliest := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)

	// Channel tidak terhubung (status berubah): buat ditolak konflik.
	if err := seed.st.UpdateChannelStatus(ctx, seed.channel.ID, store.StatusNeedsRelink, "izin mati"); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileAtomik12345")); !errors.Is(err, store.ErrLinkNotConnected) {
		t.Fatalf("buat saat channel tidak terhubung = %v, mau ErrLinkNotConnected", err)
	}
	if err := seed.st.UpdateChannelStatus(ctx, seed.channel.ID, store.StatusConnected, ""); err != nil {
		t.Fatal(err)
	}
	task, err := seed.st.CreateTask(ctx, seed.newTask("fileAtomik12345"))
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskStatus(ctx, task.ID, store.TaskFailed, 40, "jaringan putus"); err != nil {
		t.Fatal(err)
	}
	// Urutan balapan probe: gagal -> channel diputus -> ulangi.
	// Tugas gagal tetap gagal tetapi yatim; ulangi ditolak bersih.
	if err := seed.st.DeleteChannel(ctx, seed.channel.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskFailed || got.ChannelID != 0 {
		t.Fatalf("tugas gagal sesudah putus = %+v", got)
	}
	if err := seed.st.RetryTask(ctx, task.ID, earliest); !errors.Is(err, store.ErrTaskNotEligible) {
		t.Fatalf("ulangi yatim = %v, mau ErrTaskNotEligible", err)
	}
	// Buat tugas baru dengan channel lama yang sudah dihapus: konflik
	// jelas, bukan galat FK.
	if _, err := seed.st.CreateTask(ctx, seed.newTask("fileAtomikLain1")); !errors.Is(err, store.ErrLinkNotConnected) {
		t.Fatalf("buat dengan channel terhapus = %v, mau ErrLinkNotConnected", err)
	}

	// Taut ulang: tugas gagal tersambung tetapi TIDAK antre otomatis.
	relinked, err := seed.st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token-baru", seed.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = seed.st.TaskByID(ctx, task.ID)
	if got.ChannelID != relinked.ID || got.Status != store.TaskFailed {
		t.Fatalf("tugas gagal sesudah taut ulang = %+v", got)
	}
	// Jadwal kurang dari lead time: ulangi ditolak atomik.
	if err := seed.st.RetryTask(ctx, task.ID, got.PublishAt.Add(time.Minute)); !errors.Is(err, store.ErrTaskNotEligible) {
		t.Fatalf("ulangi jadwal mepet = %v, mau ErrTaskNotEligible", err)
	}
	// Channel berubah tidak terhubung: ulangi ditolak atomik.
	if err := seed.st.UpdateChannelStatus(ctx, relinked.ID, store.StatusProblem, "cek gagal"); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.RetryTask(ctx, task.ID, earliest); !errors.Is(err, store.ErrTaskNotEligible) {
		t.Fatalf("ulangi channel tidak terhubung = %v, mau ErrTaskNotEligible", err)
	}
	if err := seed.st.UpdateChannelStatus(ctx, relinked.ID, store.StatusConnected, ""); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.RetryTask(ctx, task.ID, earliest); err != nil {
		t.Fatalf("ulangi layak harus berhasil: %v", err)
	}
}

// M3: tugas yatim ber-youtube_video_id bisa lanjut sesudah taut ulang.
func TestTugasYatimBerVideoTersambungDanLanjut(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()

	in := seed.newTask("fileThumbnailGagal")
	in.PublishAt = time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	task, err := seed.st.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// Video sudah terupload, gagal di thumbnail.
	if err := seed.st.RecordTaskYouTubeVideo(ctx, task.ID, "ytVideo123", "https://studio.youtube.com/video/ytVideo123/edit"); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskStatus(ctx, task.ID, store.TaskFailed, 90, "thumbnail ditolak"); err != nil {
		t.Fatal(err)
	}
	// Ulangi -> antre -> channel diputus -> perlu_perhatian yatim.
	if err := seed.st.RetryTask(ctx, task.ID, time.Now().Add(store.MinPublishLead)); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.DeleteChannel(ctx, seed.channel.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskNeedsAttention || got.ChannelID != 0 || got.YouTubeVideoID != "ytVideo123" {
		t.Fatalf("yatim ber-video = %+v", got)
	}
	// Taut ulang channel sama: tersambung + langsung antre (jadwal layak).
	relinked, err := seed.st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token-baru", seed.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskQueued || got.ChannelID != relinked.ID ||
		got.YouTubeVideoID != "ytVideo123" || got.ErrorMessage != "" {
		t.Fatalf("sesudah taut ulang = %+v", got)
	}
	// Dan file yang sama tidak bisa dibuatkan duplikat.
	dup := seed.newTask("fileThumbnailGagal")
	dup.ChannelID = relinked.ID
	dup.PublishAt = in.PublishAt
	if _, err := seed.st.CreateTask(ctx, dup); !errors.Is(err, store.ErrDuplicateTask) {
		t.Fatalf("duplikat tugas tersambung = %v, mau ErrDuplicateTask", err)
	}
}

// M3 varian jadwal tidak layak: tetap perlu_perhatian, tetapi jalan
// ulangi berfungsi sesudah jadwal diedit (walau sudah ber-video).
func TestTugasYatimJadwalLewatTetapPerluPerhatianLaluBisaUlangi(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()

	in := seed.newTask("fileJadwalLewat12")
	in.PublishAt = time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	task, err := seed.st.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.RecordTaskYouTubeVideo(ctx, task.ID, "ytVideo456", ""); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.DeleteChannel(ctx, seed.channel.ID); err != nil {
		t.Fatal(err)
	}
	relinked, err := seed.st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token-baru", seed.admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := seed.st.TaskByID(ctx, task.ID)
	if got.Status != store.TaskNeedsAttention || got.ChannelID != relinked.ID || got.ErrorMessage == "" {
		t.Fatalf("jadwal mepet sesudah taut ulang = %+v", got)
	}
	// Ulangi sebelum jadwal diperbaiki ditolak; edit jadwal boleh
	// walau sudah ber-video; sesudah itu ulangi berhasil.
	if err := seed.st.RetryTask(ctx, task.ID, time.Now().Add(store.MinPublishLead)); !errors.Is(err, store.ErrTaskNotEligible) {
		t.Fatalf("ulangi jadwal mepet = %v, mau ErrTaskNotEligible", err)
	}
	if err := seed.st.UpdateTaskSchedule(ctx, task.ID, time.Now().Add(3*time.Hour), "WIB"); err != nil {
		t.Fatalf("edit jadwal tugas ber-video: %v", err)
	}
	if err := seed.st.RetryTask(ctx, task.ID, time.Now().Add(store.MinPublishLead)); err != nil {
		t.Fatalf("ulangi sesudah edit jadwal: %v", err)
	}
}

func TestBatalTugasPerluPerhatianBerVideoMembukaDuplikat(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	in := seed.newTask("fileVideoTerhapus")
	in.PublishAt = time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	task, err := seed.st.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.st.RecordTaskYouTubeVideo(ctx, task.ID, "ytTerhapus123", "https://studio.youtube.com/video/ytTerhapus123/edit"); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.UpdateTaskStatus(ctx, task.ID, store.TaskNeedsAttention, 100, "video tidak ditemukan"); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.CancelTask(ctx, task.ID); err != nil {
		t.Fatalf("batal perlu_perhatian ber-video: %v", err)
	}
	if _, err := seed.st.CreateTask(ctx, in); err != nil {
		t.Fatalf("tugas baru file sama sesudah batal: %v", err)
	}
}
