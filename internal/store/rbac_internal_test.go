package store

import (
	"context"
	"testing"
	"time"
)

// Defense in depth SetUserActive: walau owner tugas tidak sama
// dengan owner channel (NULL atau admin, mis. data legacy yang belum
// terpindah), menonaktifkan owner channel tetap menahan tugas antre
// channel itu, dan mengaktifkannya lagi melepasnya kembali antre.
func TestSetUserActiveOwnerChannelWalauOwnerTugasBeda(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	user2, err := st.CreateUser(ctx, "user2", "hash", RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token", user2.ID)
	if err != nil {
		t.Fatal(err)
	}
	mkTask := func(fileID string) Task {
		t.Helper()
		task, err := st.CreateTask(ctx, NewTask{
			ChannelID: channel.ID, DriveVideoFileID: fileID,
			Title: "Video " + fileID, CategoryID: "10",
			PublishAt: time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC),
			Timezone:  "WIB", CreatedBy: admin.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	nullTask := mkTask("fileNull12345678")
	adminTask := mkTask("fileAdmin1234567")
	// Paksa ketidakcocokan owner seperti data legacy: satu NULL,
	// satu admin, channel tetap milik user2.
	if _, err := st.db.ExecContext(ctx,
		`UPDATE tasks SET owner_user_id = NULL WHERE id = ?`, nullTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE tasks SET owner_user_id = ? WHERE id = ?`, admin.ID, adminTask.ID); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if err := st.SetUserActive(ctx, user2.ID, false, now); err != nil {
		t.Fatal(err)
	}
	for _, task := range []Task{nullTask, adminTask} {
		got, err := st.TaskByID(ctx, task.ID)
		if err != nil || got.Status != TaskNeedsAttention {
			t.Errorf("tugas owner beda sesudah owner channel nonaktif = %+v, %v; mau ditahan",
				got, err)
		}
		if err := st.RetryTask(ctx, task.ID, now.Add(time.Hour)); err == nil {
			t.Errorf("retry tugas %d owner channel nonaktif harus ditolak", task.ID)
		}
	}
	if err := st.SetUserActive(ctx, user2.ID, true, now); err != nil {
		t.Fatal(err)
	}
	for _, task := range []Task{nullTask, adminTask} {
		got, err := st.TaskByID(ctx, task.ID)
		if err != nil || got.Status != TaskQueued {
			t.Errorf("tugas owner beda sesudah owner channel aktif lagi = %+v, %v; mau antre",
				got, err)
		}
	}
}
