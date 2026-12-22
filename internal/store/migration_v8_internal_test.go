package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v8 menghapus setting API key Drive lama (keputusan user
// 2026-12-22: hapus total) tanpa menyentuh setting/data lain.
func TestMigrasiV8HapusAPIKeyDriveDataUtuh(t *testing.T) {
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
	for i := 0; i < 7; i++ {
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
	for _, stmt := range []string{
		`INSERT INTO settings (key, value, updated_at)
		 VALUES ('drive_api_key_enc', 'v1.ciphertext-lama', '` + now + `')`,
		`INSERT INTO settings (key, value, updated_at)
		 VALUES ('google_client_id', 'client-123.apps.googleusercontent.com', '` + now + `')`,
		`INSERT INTO users (id, username, password_hash, role, created_at, updated_at)
		 VALUES (1, 'admin', 'hash', 'admin', '` + now + `', '` + now + `')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi v8: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM settings WHERE key = 'drive_api_key_enc'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("setting drive_api_key_enc masih ada sesudah migrasi v8")
	}
	var clientID string
	if err := db.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = 'google_client_id'`).Scan(&clientID); err != nil {
		t.Fatalf("setting lain ikut hilang: %v", err)
	}
	if clientID != "client-123.apps.googleusercontent.com" {
		t.Errorf("google_client_id = %q, mau utuh", clientID)
	}
	var users int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Errorf("users = %d, mau 1 utuh", users)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Errorf("migrate kedua (idempoten): %v", err)
	}
}
