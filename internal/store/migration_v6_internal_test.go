package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v6 di atas database v0.1 (v1..v5) yang sudah berisi user,
// kredensial, channel, akun Drive ber-token, tugas antre/selesai/
// perlu_perhatian (termasuk yatim Drive), dan state OAuth drive:
// tabel/kolom token Drive hilang tuntas, data lain utuh, resource key
// kosong, pesan perlu_perhatian soal Drive diputus diganti jalan
// keluar link berbagi.
func TestMigrasiV6HapusTautanDriveDataUtuh(t *testing.T) {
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
	for i := 0; i < 5; i++ {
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
		`INSERT INTO google_credentials (id, client_id, client_secret_enc, created_at, updated_at)
		 VALUES (1, 'client-1', 'v1.secret', '` + now + `', '` + now + `')`,
		`INSERT INTO channels (id, youtube_channel_id, title, refresh_token_enc, created_at, updated_at)
		 VALUES (1, 'UC123', 'Channel Satu', 'v1.token-channel', '` + now + `', '` + now + `')`,
		`INSERT INTO drive_accounts (id, google_account_id, email, display_name, refresh_token_enc, created_at, updated_at)
		 VALUES (1, 'perm-1', 'drive@example.com', 'Drive Satu', 'v1.token-drive-rahasia', '` + now + `', '` + now + `')`,
		`INSERT INTO oauth_states (state_hash, session_id, user_id, purpose, redirect_uri, expires_at, created_at)
		 VALUES ('hash-drive', 'sesi', 1, 'drive', 'https://x/oauth/callback', '` + now + `', '` + now + `')`,
		`INSERT INTO oauth_states (state_hash, session_id, user_id, purpose, redirect_uri, expires_at, created_at)
		 VALUES ('hash-channel', 'sesi', 1, 'channel', 'https://x/oauth/callback', '` + now + `', '` + now + `')`,
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	insertTask := func(id int, channelID, driveID any, fileID, status, errMsg string, offset int) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `
			INSERT INTO tasks (id, channel_id, youtube_channel_id, channel_title,
				drive_account_id, drive_google_account_id, drive_email, drive_label,
				drive_video_file_id, drive_thumbnail_file_id, title, description,
				tags, category_id, made_for_kids, contains_synthetic, publish_at,
				status, progress_percent, error_message, created_by,
				created_at, updated_at, upload_offset, drive_size)
			VALUES (?, ?, 'UC123', 'Channel Satu', ?, 'perm-1', 'drive@example.com',
				'Drive Satu', ?, 'thumbFile123456', 'Video Lama', 'deskripsi',
				'["musik"]', '10', 0, 1, ?, ?, 25, ?, 2, ?, ?, ?, 12345)`,
			id, channelID, driveID, fileID, now, status, errMsg, now, now, offset); err != nil {
			t.Fatal(err)
		}
	}
	insertTask(1, 1, 1, "fileAntre1234567", TaskQueued, "", 0)
	insertTask(2, 1, nil, "filePerhatian123", TaskNeedsAttention,
		"Akun Google Drive tugas ini sudah diputuskan dari AwanPlod. Tautkan ulang akun Drive yang sama agar tugas ini tersambung kembali, lalu ulangi bila belum kembali antre.", 4096)
	insertTask(3, nil, nil, "fileSelesai12345", TaskDone, "", 12345)

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi v6: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi ulang: %v", err)
	}

	// Tabel Drive + kolomnya hilang tuntas.
	var tableCount int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='drive_accounts'`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 0 {
		t.Error("tabel drive_accounts masih ada sesudah v6")
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(tasks)`)
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	rows.Close()
	for _, gone := range []string{"drive_account_id", "drive_label", "drive_google_account_id", "drive_email"} {
		if columns[gone] {
			t.Errorf("kolom %s masih ada sesudah v6", gone)
		}
	}
	for _, want := range []string{"drive_video_resource_key", "drive_thumbnail_resource_key"} {
		if !columns[want] {
			t.Errorf("kolom %s belum ada sesudah v6", want)
		}
	}

	// Data utuh: user, kredensial, channel, tugas.
	if n, err := s.CountUsers(ctx); err != nil || n != 2 {
		t.Errorf("user sesudah v6 = %d, %v; mau 2", n, err)
	}
	creds, err := s.GoogleCredentials(ctx)
	if err != nil || creds.ClientID != "client-1" {
		t.Errorf("kredensial sesudah v6 = %+v, %v", creds, err)
	}
	channels, err := s.ListChannels(ctx)
	if err != nil || len(channels) != 1 || channels[0].RefreshTokenEnc != "v1.token-channel" {
		t.Errorf("channel sesudah v6 = %+v, %v", channels, err)
	}
	tasks, err := s.ListTasks(ctx, TaskFilter{})
	if err != nil || len(tasks) != 3 {
		t.Fatalf("tugas sesudah v6 = %d, %v; mau 3", len(tasks), err)
	}
	byFile := map[string]Task{}
	for _, task := range tasks {
		byFile[task.DriveVideoFileID] = task
		if task.DriveVideoResourceKey != "" || task.DriveThumbnailResourceKey != "" {
			t.Errorf("resource key tugas lama harus kosong: %+v", task)
		}
	}
	antre := byFile["fileAntre1234567"]
	if antre.Status != TaskQueued || antre.ChannelID != 1 || antre.CreatedBy != 2 ||
		antre.Title != "Video Lama" || len(antre.Tags) != 1 {
		t.Errorf("tugas antre berubah: %+v", antre)
	}
	perhatian := byFile["filePerhatian123"]
	if perhatian.Status != TaskNeedsAttention || perhatian.UploadOffset != 4096 ||
		!strings.Contains(perhatian.ErrorMessage, "link berbagi") ||
		strings.Contains(perhatian.ErrorMessage, "Tautkan ulang akun Drive") {
		t.Errorf("tugas perlu_perhatian = %+v", perhatian)
	}
	if selesai := byFile["fileSelesai12345"]; selesai.Status != TaskDone || selesai.YouTubeChannelID != "UC123" {
		t.Errorf("tugas selesai berubah: %+v", selesai)
	}
	// Tugas perlu_perhatian lama kini bisa diulangi (channel utuh,
	// tidak ada lagi syarat akun Drive).
	if err := s.RetryTask(ctx, perhatian.ID, time.Now().Add(-time.Hour)); err != nil {
		t.Errorf("ulangi tugas lama sesudah v6: %v", err)
	}

	// State OAuth drive dibuang, channel dipertahankan, tujuan drive
	// ditolak skema baru.
	var stateCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_states`).Scan(&stateCount); err != nil {
		t.Fatal(err)
	}
	if stateCount != 1 {
		t.Errorf("oauth_states sesudah v6 = %d, mau 1 (channel saja)", stateCount)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO oauth_states (state_hash, session_id, user_id, purpose, redirect_uri, expires_at, created_at)
		VALUES ('hash-drive-2', 'sesi', 1, 'drive', 'https://x/oauth/callback', ?, ?)`, now, now); err == nil {
		t.Error("purpose drive harus ditolak skema v6")
	}
	// Indeks anti-duplikat tetap bekerja sesudah pembangunan ulang.
	if _, err := s.CreateTask(ctx, NewTask{
		ChannelID: 1, DriveVideoFileID: "fileAntre1234567", Title: "Duplikat",
		CategoryID: "10", PublishAt: time.Now().Add(3 * time.Hour),
		Timezone: "WIB", CreatedBy: 1,
	}); err == nil {
		t.Error("duplikat channel+file harus tetap ditolak sesudah v6")
	}
}
