package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v7 RBAC di atas database berisi data lama (admin, operator,
// dua channel tanpa owner, tugas, state OAuth): channel tertua jadi
// milik admin pertama, channel lain tanpa owner (admin saja, unik
// 1:1 tidak dilanggar), tugas lama pemiliknya mengikuti channel/
// pembuat, akun lama aktif, state OAuth target = yang memulai, dan
// tabel log aktivitas tersedia. Data tidak rusak.
func TestMigrasiV7RBACDataLamaUtuh(t *testing.T) {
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
	for i := 0; i < 6; i++ {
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
	stmts := []string{
		`INSERT INTO users (id, username, password_hash, role, created_at, updated_at)
		 VALUES (1, 'admin', 'hash', 'admin', '` + now + `', '` + now + `')`,
		`INSERT INTO users (id, username, password_hash, role, created_at, updated_at)
		 VALUES (2, 'operator', 'hash', 'operator', '` + now + `', '` + now + `')`,
		`INSERT INTO channels (id, youtube_channel_id, title, refresh_token_enc, status, created_at, updated_at)
		 VALUES (1, 'UC123', 'Channel Satu', 'v1.token-1', 'terhubung', '` + now + `', '` + now + `')`,
		`INSERT INTO channels (id, youtube_channel_id, title, refresh_token_enc, status, created_at, updated_at)
		 VALUES (2, 'UC456', 'Channel Dua', 'v1.token-2', 'terhubung', '` + now + `', '` + now + `')`,
		`INSERT INTO tasks (id, channel_id, youtube_channel_id, channel_title,
			drive_video_file_id, title, description, tags, category_id,
			made_for_kids, contains_synthetic, publish_at, timezone, status,
			progress_percent, created_by, created_at, updated_at)
		 VALUES (1, 1, 'UC123', 'Channel Satu', 'fileSatu1234567', 'Video Satu',
			'', '[]', '10', 0, 1, '` + now + `', 'WIB', 'antre', 0, 2, '` + now + `', '` + now + `')`,
		`INSERT INTO tasks (id, channel_id, youtube_channel_id, channel_title,
			drive_video_file_id, title, description, tags, category_id,
			made_for_kids, contains_synthetic, publish_at, timezone, status,
			progress_percent, created_by, created_at, updated_at)
		 VALUES (2, 2, 'UC456', 'Channel Dua', 'fileDua12345678', 'Video Dua',
			'', '[]', '10', 0, 1, '` + now + `', 'WIB', 'selesai', 100, 2, '` + now + `', '` + now + `')`,
		`INSERT INTO oauth_states (state_hash, session_id, user_id, purpose, redirect_uri, expires_at, created_at)
		 VALUES ('hash-channel', 'sesi', 1, 'channel', 'https://x/oauth/callback', '` + now + `', '` + now + `')`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrate v7: %v", err)
	}
	var version int
	if err := db.QueryRowContext(ctx,
		`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != len(migrations) {
		t.Errorf("versi skema = %d, mau %d", version, len(migrations))
	}

	channels, err := s.ListChannels(ctx)
	if err != nil || len(channels) != 2 {
		t.Fatalf("channel sesudah migrasi = %v, %v", channels, err)
	}
	if channels[0].OwnerUserID != 1 || channels[0].OwnerUsername != "admin" {
		t.Errorf("channel tertua owner = %d/%q, mau admin pertama", channels[0].OwnerUserID, channels[0].OwnerUsername)
	}
	if channels[1].OwnerUserID != 0 {
		t.Errorf("channel kedua owner = %d, mau 0 (admin saja, unik 1:1)", channels[1].OwnerUserID)
	}
	// Indeks unik owner menolak channel kedua untuk admin yang sama.
	if _, err := db.ExecContext(ctx,
		`UPDATE channels SET owner_user_id = 1 WHERE id = 2`); err == nil {
		t.Error("indeks unik owner_user_id tidak menolak dua channel satu akun")
	}

	tasks, err := s.ListTasks(ctx, TaskFilter{})
	if err != nil || len(tasks) != 2 {
		t.Fatalf("tugas sesudah migrasi = %v, %v", tasks, err)
	}
	byID := map[int64]Task{}
	for _, task := range tasks {
		byID[task.ID] = task
	}
	if byID[1].OwnerUserID != 1 {
		t.Errorf("tugas channel admin owner = %d, mau 1", byID[1].OwnerUserID)
	}
	if byID[2].OwnerUserID != 2 {
		t.Errorf("tugas channel tanpa owner owner = %d, mau pembuatnya 2", byID[2].OwnerUserID)
	}

	users, err := s.ListUsers(ctx)
	if err != nil || len(users) != 2 {
		t.Fatalf("user sesudah migrasi = %v, %v", users, err)
	}
	for _, user := range users {
		if !user.Active {
			t.Errorf("akun lama %s tidak aktif sesudah migrasi", user.Username)
		}
	}

	state, err := s.ConsumeOAuthState(ctx, "hash-channel")
	if err != nil || state.UserID != 1 || state.TargetUserID != 1 {
		t.Errorf("state OAuth lama = %+v, %v; mau target = yang memulai", state, err)
	}

	if err := s.LogActivity(ctx, ActivityEntry{
		UserID: 2, ActorLabel: "worker", Action: "tugas_selesai",
		Message: "Upload selesai.",
	}); err != nil {
		t.Errorf("tabel activity_log tidak siap: %v", err)
	}
	// Migrasi idempoten.
	if err := s.Migrate(ctx); err != nil {
		t.Errorf("migrate kedua: %v", err)
	}
}
