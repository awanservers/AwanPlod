package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v4 (dilanjutkan v5+v6) di atas database v3 yang sudah
// berisi tugas: snapshot channel ter-backfill dari baris yang masih
// tertaut, tugas yang sudah yatim sebelum v4 snapshot-nya tetap
// kosong, dan kolom/tabel Drive lama dibuang v6 tanpa merusak tugas.
func TestMigrasiV4BackfillSnapshot(t *testing.T) {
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
	// Terapkan hanya v1..v3, seperti database produksi sebelum fixer ini.
	for i := 0; i < 3; i++ {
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
		INSERT INTO channels (id, youtube_channel_id, title, refresh_token_enc, created_at, updated_at)
		VALUES (1, 'UC123', 'Channel Satu', 'v1.token', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO drive_accounts (id, google_account_id, email, display_name, refresh_token_enc, created_at, updated_at)
		VALUES (1, 'perm-1', 'drive@example.com', 'Drive Satu', 'v1.token', ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	insertTask := func(channelID, driveID any, fileID, status string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO tasks (channel_id, channel_title, drive_account_id, drive_label,
				drive_video_file_id, title, category_id, made_for_kids,
				contains_synthetic, publish_at, status, created_at, updated_at)
			VALUES (?, 'Channel Satu', ?, 'Drive Satu', ?, 'Video', '10', 0, 1, ?, ?, ?, ?)`,
			channelID, driveID, fileID, now, status, now, now); err != nil {
			t.Fatal(err)
		}
	}
	insertTask(1, 1, "fileTertaut12345", TaskDone)
	insertTask(nil, nil, "fileYatimLama123", TaskNeedsAttention)

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi v4: %v", err)
	}
	// Idempoten.
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi ulang: %v", err)
	}

	var ytID string
	if err := db.QueryRowContext(ctx, `
		SELECT youtube_channel_id
		FROM tasks WHERE drive_video_file_id = 'fileTertaut12345'`).
		Scan(&ytID); err != nil {
		t.Fatal(err)
	}
	if ytID != "UC123" {
		t.Errorf("backfill = %q", ytID)
	}
	if err := db.QueryRowContext(ctx, `
		SELECT youtube_channel_id FROM tasks
		WHERE drive_video_file_id = 'fileYatimLama123'`).Scan(&ytID); err != nil {
		t.Fatal(err)
	}
	if ytID != "" {
		t.Errorf("yatim lama snapshot = %q, mau kosong", ytID)
	}
	// Indeks snapshot menolak duplikat selesai untuk channel yang sama
	// walau channel_id baris baru berbeda.
	if _, err := db.ExecContext(ctx, `
		INSERT INTO tasks (channel_id, youtube_channel_id, drive_video_file_id,
			title, category_id, made_for_kids, contains_synthetic,
			publish_at, status, created_at, updated_at)
		VALUES (NULL, 'UC123', 'fileTertaut12345', 'Duplikat', '10', 0, 1, ?, 'antre', ?, ?)`,
		now, now, now); err == nil {
		t.Error("indeks snapshot harus menolak duplikat channel+file")
	}
}
