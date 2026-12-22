package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v5 di atas database v4 yang sudah berisi tugas: kolom worker
// ditambahkan dengan nilai bawaan aman dan tugas lama tetap terbaca.
func TestMigrasiV5KolomWorker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "awanplod.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	defer s.Close()
	ctx := context.Background()

	if _, err := db.ExecContext(ctx, `
		CREATE TABLE schema_migrations (
			version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := db.ExecContext(ctx, migrations[i]); err != nil {
			t.Fatalf("migrasi v%d: %v", i+1, err)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			i+1, formatTime(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	now := formatTime(time.Now())
	if _, err := db.ExecContext(ctx, `
		INSERT INTO tasks (drive_video_file_id, title, category_id,
			made_for_kids, contains_synthetic, publish_at, status,
			created_at, updated_at)
		VALUES ('fileLama1234567', 'Video Lama', '10', 0, 1, ?, 'antre', ?, ?)`,
		now, now, now); err != nil {
		t.Fatal(err)
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi v5: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi ulang: %v", err)
	}
	var version int
	if err := db.QueryRowContext(ctx,
		`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != len(migrations) {
		t.Errorf("versi migrasi = %d, mau %d", version, len(migrations))
	}
	tasks, err := s.ListTasks(ctx, TaskFilter{})
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tugas lama sesudah v5: %v %v", tasks, err)
	}
	task := tasks[0]
	if task.UploadOffset != 0 || task.DriveSize != 0 || task.Attempts != 0 ||
		task.ThumbnailDone || !task.NextAttemptAt.IsZero() || !task.SyncedPublishAt.IsZero() {
		t.Errorf("kolom worker tugas lama = %+v", task)
	}
}
