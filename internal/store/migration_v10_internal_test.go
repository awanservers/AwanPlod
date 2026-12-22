package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v10 menambah kolom handle channel; channel lama utuh
// dengan handle kosong (terisi saat Cek Ulang/tautkan ulang).
func TestMigrasiV10HandleChannelDataUtuh(t *testing.T) {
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
	for i := 0; i < 9; i++ {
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
		`INSERT INTO users (id, username, password_hash, role, created_at, updated_at)
		 VALUES (1, '50rain', 'hash', 'operator', '` + now + `', '` + now + `')`,
		`INSERT INTO channels (youtube_channel_id, title, owner_user_id,
			refresh_token_enc, status, created_at, updated_at)
		 VALUES ('UCPtErzBbkBUvFnJZk_o8hlQ', '50 States of Rain', 1,
			'v1.token', 'terhubung', '` + now + `', '` + now + `')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi v10: %v", err)
	}
	ch, err := s.ChannelByOwner(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ch.YouTubeChannelID != "UCPtErzBbkBUvFnJZk_o8hlQ" || ch.Title != "50 States of Rain" ||
		ch.Handle != "" || ch.Status != StatusConnected {
		t.Errorf("channel lama sesudah migrasi v10 = %+v", ch)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Errorf("migrate kedua (idempoten): %v", err)
	}
}
