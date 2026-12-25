package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Migrasi v11 menambah tabel reach; data channel lama utuh.
// Backfill periode sama menggantikan data tanggal itu, agregat
// CTR tertimbang impressions.
func TestMigrasiV11ReachDanBackfill(t *testing.T) {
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
	for i := 0; i < 10; i++ {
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
		`INSERT INTO channels (youtube_channel_id, title, owner_user_id, handle,
			refresh_token_enc, status, created_at, updated_at)
		 VALUES ('UC1', 'Channel Satu', 1, 'Satu', 'v1.token', 'terhubung',
			'` + now + `', '` + now + `')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrasi v11: %v", err)
	}
	ch, err := s.ChannelByOwner(ctx, 1)
	if err != nil || ch.Title != "Channel Satu" || ch.Handle != "Satu" {
		t.Fatalf("channel lama rusak sesudah v11: %+v %v", ch, err)
	}

	d20 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	d21 := d20.AddDate(0, 0, 1)
	d22 := d20.AddDate(0, 0, 2)
	// Laporan pertama 20 Des, lalu backfill periode sama, lalu 21 Des.
	if err := s.SaveReachReport(ctx, "UC1", "repLama", d20, d21, d21,
		[]ReachDay{{VideoID: "v1", Date: "2026-12-20", Impressions: 999999, Clicks: 499999}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReachReport(ctx, "UC1", "repBaru", d20, d21, d22,
		[]ReachDay{{VideoID: "v1", Date: "2026-12-20", Impressions: 1000, Clicks: 100}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReachReport(ctx, "UC1", "rep21", d21, d22, d22,
		[]ReachDay{{VideoID: "v1", Date: "2026-12-21", Impressions: 9000, Clicks: 180}}); err != nil {
		t.Fatal(err)
	}
	agg, err := s.ReachAggregates(ctx, "UC1", "2026-12-01", "2026-12-22")
	if err != nil {
		t.Fatal(err)
	}
	got := agg["v1"]
	if got.Impressions != 10000 || got.Clicks != 280 {
		t.Errorf("agregat = %+v, mau 10000 imp 280 klik (CTR 2.8%%)", got)
	}
	// Rentang sempit hanya 21 Des.
	agg, err = s.ReachAggregates(ctx, "UC1", "2026-12-21", "2026-12-21")
	if err != nil || agg["v1"].Impressions != 9000 {
		t.Errorf("agregat 21 Des = %+v %v", agg, err)
	}
	done, err := s.ReachReportProcessed(ctx, "repBaru")
	if err != nil || !done {
		t.Errorf("repBaru harus terproses: %v %v", done, err)
	}
	has, err := s.ReachHasData(ctx, "UC1")
	if err != nil || !has {
		t.Errorf("ReachHasData = %v %v", has, err)
	}
	has, err = s.ReachHasData(ctx, "UC_LAIN")
	if err != nil || has {
		t.Errorf("ReachHasData channel lain = %v %v", has, err)
	}
}

// Regresi produksi 25 Des 2026: periode laporan harian mulai
// 08.00 UTC (tengah malam Pacific) dan diproses terbaru dulu.
// Laporan lama tidak boleh menghapus data hari berikutnya.
func TestReachPeriodePacificTidakMenghapusHariBerikutnya(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "awanplod.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	defer s.Close()
	ctx := context.Background()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dec3 := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	dec2 := dec3.AddDate(0, 0, -1)
	if err := s.SaveReachReport(ctx, "UC1", "rep3", dec3, dec3.AddDate(0, 0, 1), dec3,
		[]ReachDay{{VideoID: "v1", Date: "2026-12-03", Impressions: 300, Clicks: 30}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveReachReport(ctx, "UC1", "rep2", dec2, dec3, dec3,
		[]ReachDay{{VideoID: "v1", Date: "2026-12-02", Impressions: 200, Clicks: 20}}); err != nil {
		t.Fatal(err)
	}
	agg, err := s.ReachAggregates(ctx, "UC1", "2026-12-01", "2026-12-31")
	if err != nil || agg["v1"].Impressions != 500 {
		t.Errorf("agregat = %+v %v, mau 500", agg, err)
	}
}
