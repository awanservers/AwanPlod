package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

// 1 akun = 1 channel ditegakkan store: akun yang sudah punya channel
// tidak bisa ditimpa channel lain, channel yang sudah dimiliki akun
// lain tidak bisa diambil, tautkan ulang channel yang sama boleh.
func TestSatuAkunSatuChannelStore(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := st.CreateUser(ctx, "operator", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token", operator.ID); err != nil {
		t.Fatal(err)
	}
	// Akun sama, channel lain: ditolak.
	if _, err := st.UpsertChannel(ctx, "UC999", "Channel Lain", "", "v1.token", operator.ID); !errors.Is(err, store.ErrUserAlreadyHasChannel) {
		t.Errorf("channel kedua akun sama = %v, mau ErrUserAlreadyHasChannel", err)
	}
	// Channel sama, akun lain: ditolak.
	if _, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token", admin.ID); !errors.Is(err, store.ErrChannelOwnedByOther) {
		t.Errorf("channel sama akun lain = %v, mau ErrChannelOwnedByOther", err)
	}
	// Tautkan ulang channel yang sama oleh pemiliknya: boleh.
	again, err := st.UpsertChannel(ctx, "UC123", "Channel Satu Baru", "", "v1.token-baru", operator.ID)
	if err != nil || again.OwnerUserID != operator.ID || again.OwnerUsername != "operator" {
		t.Errorf("tautkan ulang pemilik = %+v, %v", again, err)
	}
	// ChannelByOwner.
	own, err := st.ChannelByOwner(ctx, operator.ID)
	if err != nil || own.YouTubeChannelID != "UC123" {
		t.Errorf("ChannelByOwner = %+v, %v", own, err)
	}
	if _, err := st.ChannelByOwner(ctx, admin.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ChannelByOwner admin tanpa channel = %v, mau ErrNotFound", err)
	}
	// Sesudah diputus admin, akun bisa menautkan channel lain.
	if err := st.DeleteChannel(ctx, own.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertChannel(ctx, "UC999", "Channel Lain", "", "v1.token", operator.ID); err != nil {
		t.Errorf("tautkan sesudah putus harus boleh: %v", err)
	}
}

// Nonaktif akun: sesi tercabut, tugas antre ditahan perlu_perhatian,
// retry ditolak store; aktif lagi tugas yang jadwalnya layak kembali
// antre otomatis.
func TestSetUserActiveTahanDanAktifkanLagi(t *testing.T) {
	seed := seedTaskStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	// Tugas seed pemiliknya admin (pemilik channel).
	task, err := seed.st.CreateTask(ctx, seed.newTask("fileNonaktif12345"))
	if err != nil {
		t.Fatal(err)
	}
	if task.OwnerUserID != seed.admin.ID {
		t.Fatalf("owner tugas = %d, mau admin %d", task.OwnerUserID, seed.admin.ID)
	}
	if err := seed.st.CreateSession(ctx, "hash-sesi", seed.admin, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := seed.st.SetUserActive(ctx, seed.admin.ID, false, now); err != nil {
		t.Fatal(err)
	}
	user, _ := seed.st.UserByID(ctx, seed.admin.ID)
	if user.Active {
		t.Error("akun masih aktif sesudah dinonaktifkan")
	}
	if _, err := seed.st.UserBySession(ctx, "hash-sesi"); err == nil {
		t.Error("sesi akun nonaktif masih hidup")
	}
	task, _ = seed.st.TaskByID(ctx, task.ID)
	if task.Status != store.TaskNeedsAttention ||
		!strings.Contains(task.ErrorMessage, "dinonaktifkan") {
		t.Fatalf("tugas antre akun nonaktif = %+v, mau perlu_perhatian ditahan", task)
	}
	if err := seed.st.RetryTask(ctx, task.ID, now.Add(time.Hour)); err == nil {
		t.Error("retry tugas akun nonaktif harus ditolak store")
	}
	// Aktif lagi: tugas kembali antre (jadwal seed 24 Des, layak).
	if err := seed.st.SetUserActive(ctx, seed.admin.ID, true, now); err != nil {
		t.Fatal(err)
	}
	task, _ = seed.st.TaskByID(ctx, task.ID)
	if task.Status != store.TaskQueued || task.ErrorMessage != "" {
		t.Errorf("tugas sesudah aktif lagi = %+v, mau antre bersih", task)
	}
	if err := seed.st.SetUserActive(ctx, 9999, false, now); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("nonaktifkan akun tak ada = %v, mau ErrNotFound", err)
	}
}

// Log aktivitas terfilter per akun; admin (filter 0) melihat semua.
func TestLogAktivitasFilterPerAkun(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := st.CreateUser(ctx, "operator", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	entries := []store.ActivityEntry{
		{UserID: operator.ID, ActorUserID: operator.ID, ActorLabel: "operator",
			Action: "login", Message: "Berhasil masuk ke panel."},
		{UserID: operator.ID, ActorUserID: admin.ID, ActorLabel: "admin",
			Action: "channel_ditautkan", Message: "Channel ditautkan admin untuk operator."},
		{UserID: admin.ID, ActorUserID: admin.ID, ActorLabel: "admin",
			Action: "login", Message: "Berhasil masuk ke panel."},
		{UserID: 0, Action: "login_gagal", Message: "Percobaan masuk gagal nama asing."},
	}
	for _, entry := range entries {
		if err := st.LogActivity(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	mine, err := st.ListActivity(ctx, operator.ID, 200)
	if err != nil || len(mine) != 2 {
		t.Fatalf("log operator = %d, %v; mau 2", len(mine), err)
	}
	for _, entry := range mine {
		if entry.Username != "operator" {
			t.Errorf("log operator bocor akun lain: %+v", entry)
		}
	}
	all, err := st.ListActivity(ctx, 0, 200)
	if err != nil || len(all) != 4 {
		t.Errorf("log semua = %d, %v; mau 4", len(all), err)
	}
}

// Regresi M1: channel legacy tanpa owner -> admin buat tugas (owner
// tugas admin lewat COALESCE) -> admin pasangkan channel ke user2
// lewat tautkan ulang -> user2 nonaktif. Owner tugas aktif + log-nya
// harus pindah ke user2 saat pemasangan, riwayat selesai/dibatalkan
// tetap admin, dan penonaktifan user2 menahan tugas antre itu.
func TestPasangkanChannelLegacyPindahOwnerTugasAktif(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	temp, err := st.CreateUser(ctx, "temp", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	user2, err := st.CreateUser(ctx, "user2", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := st.UpsertChannel(ctx, "UC123", "Channel Legacy", "", "v1.token", temp.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Akun pemilik lama dihapus: channel jadi legacy tanpa owner.
	if err := st.DeleteOperator(ctx, temp.ID); err != nil {
		t.Fatal(err)
	}
	channel, err = st.ChannelByID(ctx, channel.ID)
	if err != nil || channel.OwnerUserID != 0 {
		t.Fatalf("channel legacy = %+v, %v; mau tanpa owner", channel, err)
	}
	newTask := func(fileID string) store.Task {
		t.Helper()
		task, err := st.CreateTask(ctx, store.NewTask{
			ChannelID: channel.ID, DriveVideoFileID: fileID,
			Title: "Video " + fileID, CategoryID: "10",
			PublishAt: time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
			Timezone:  "WIB", CreatedBy: admin.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		if task.OwnerUserID != admin.ID {
			t.Fatalf("owner tugas channel legacy = %d, mau admin %d",
				task.OwnerUserID, admin.ID)
		}
		return task
	}
	antre := newTask("fileAntre1234567")
	gagal := newTask("fileGagal1234567")
	if err := st.UpdateTaskStatus(ctx, gagal.ID, store.TaskFailed, 40, "jaringan"); err != nil {
		t.Fatal(err)
	}
	perhatian := newTask("filePerhatian123")
	if err := st.UpdateTaskStatus(ctx, perhatian.ID, store.TaskNeedsAttention, 0, "ditahan"); err != nil {
		t.Fatal(err)
	}
	selesai := newTask("fileSelesai12345")
	if err := st.UpdateTaskStatus(ctx, selesai.ID, store.TaskDone, 100, ""); err != nil {
		t.Fatal(err)
	}
	batal := newTask("fileBatal1234567")
	if err := st.CancelTask(ctx, batal.ID); err != nil {
		t.Fatal(err)
	}
	for _, task := range []store.Task{antre, selesai} {
		if err := st.LogActivity(ctx, store.ActivityEntry{
			UserID: admin.ID, ActorUserID: admin.ID, ActorLabel: "admin",
			Action: "tugas_dibuat", Message: "Tugas dibuat admin.",
			TaskID: task.ID, ChannelID: channel.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Admin memasangkan channel legacy ke user2 lewat tautkan ulang.
	if _, err := st.UpsertChannel(ctx, "UC123", "Channel Legacy", "", "v1.token-baru", user2.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		task  store.Task
		owner int64
	}{
		{antre, user2.ID}, {gagal, user2.ID}, {perhatian, user2.ID},
		{selesai, admin.ID}, {batal, admin.ID},
	} {
		got, err := st.TaskByID(ctx, tc.task.ID)
		if err != nil || got.OwnerUserID != tc.owner {
			t.Errorf("tugas %s owner = %d, %v; mau %d",
				got.Status, got.OwnerUserID, err, tc.owner)
		}
	}
	// Log tugas aktif ikut user2; log riwayat selesai tetap admin.
	logUser2, err := st.ListActivity(ctx, user2.ID, 50)
	if err != nil || len(logUser2) != 1 || logUser2[0].TaskID != antre.ID {
		t.Errorf("log user2 = %+v, %v; mau log tugas antre saja", logUser2, err)
	}
	logAdmin, err := st.ListActivity(ctx, admin.ID, 50)
	if err != nil || len(logAdmin) != 1 || logAdmin[0].TaskID != selesai.ID {
		t.Errorf("log admin = %+v, %v; mau log tugas selesai saja", logAdmin, err)
	}

	// User2 nonaktif: tugas antre ditahan, bukan terupload.
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if err := st.SetUserActive(ctx, user2.ID, false, now); err != nil {
		t.Fatal(err)
	}
	got, _ := st.TaskByID(ctx, antre.ID)
	if got.Status != store.TaskNeedsAttention ||
		!strings.Contains(got.ErrorMessage, "dinonaktifkan") {
		t.Fatalf("tugas sesudah user2 nonaktif = %+v, mau ditahan", got)
	}
	if err := st.RetryTask(ctx, antre.ID, now.Add(time.Hour)); err == nil {
		t.Error("retry tugas pemilik channel nonaktif harus ditolak")
	}
	// Aktif lagi: kembali antre.
	if err := st.SetUserActive(ctx, user2.ID, true, now); err != nil {
		t.Fatal(err)
	}
	got, _ = st.TaskByID(ctx, antre.ID)
	if got.Status != store.TaskQueued {
		t.Errorf("tugas sesudah user2 aktif lagi = %+v, mau antre", got)
	}
}

// Varian owner tugas NULL: tugas dibuat saat channel dimiliki akun
// yang kemudian dihapus (owner tugas + owner channel jadi NULL),
// lalu channel dipasangkan ke user2. Owner tugas harus pindah ke
// user2 dan penonaktifannya menahan tugas.
func TestPasangkanChannelOwnerTugasNullPindahKePemilikBaru(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	temp, err := st.CreateUser(ctx, "temp", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	user2, err := st.CreateUser(ctx, "user2", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := st.UpsertChannel(ctx, "UC123", "Channel Legacy", "", "v1.token", temp.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateTask(ctx, store.NewTask{
		ChannelID: channel.ID, DriveVideoFileID: "fileNull12345678",
		Title: "Video Null", CategoryID: "10",
		PublishAt: time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
		Timezone:  "WIB", CreatedBy: admin.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOperator(ctx, temp.ID); err != nil {
		t.Fatal(err)
	}
	task, _ = st.TaskByID(ctx, task.ID)
	channel, _ = st.ChannelByID(ctx, channel.ID)
	if task.OwnerUserID != 0 || channel.OwnerUserID != 0 {
		t.Fatalf("sesudah pemilik dihapus tugas owner %d channel owner %d, mau 0/0",
			task.OwnerUserID, channel.OwnerUserID)
	}
	if _, err := st.UpsertChannel(ctx, "UC123", "Channel Legacy", "", "v1.token-baru", user2.ID); err != nil {
		t.Fatal(err)
	}
	task, _ = st.TaskByID(ctx, task.ID)
	if task.OwnerUserID != user2.ID {
		t.Fatalf("owner tugas NULL sesudah dipasangkan = %d, mau user2 %d",
			task.OwnerUserID, user2.ID)
	}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if err := st.SetUserActive(ctx, user2.ID, false, now); err != nil {
		t.Fatal(err)
	}
	task, _ = st.TaskByID(ctx, task.ID)
	if task.Status != store.TaskNeedsAttention {
		t.Errorf("tugas varian NULL sesudah user2 nonaktif = %+v, mau ditahan", task)
	}
}
