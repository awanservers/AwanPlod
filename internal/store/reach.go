package store

import (
	"context"
	"database/sql"
	"time"
)

// ReachDay adalah data impressions satu video satu tanggal.
type ReachDay struct {
	VideoID     string
	Date        string // YYYY-MM-DD
	Impressions int64
	Clicks      float64
}

// ReachAggregate adalah total impressions + clicks satu video pada
// satu rentang; CTR agregat = Clicks/Impressions (tertimbang).
type ReachAggregate struct {
	Impressions int64
	Clicks      float64
}

// ReachReportProcessed melaporkan file laporan reach ini sudah
// pernah diproses (tidak perlu diunduh lagi).
func (s *Store) ReachReportProcessed(ctx context.Context, reportID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM reach_reports WHERE report_id = ?`, reportID).Scan(&n)
	return n > 0, err
}

// SaveReachReport menyimpan satu file laporan reach dalam satu
// transaksi: data lama channel ini pada periode laporan diganti
// (backfill createTime lebih baru menang), baris CSV dimasukkan,
// lalu laporan ditandai terproses. Periode [start, end) dalam
// tanggal; end nol berarti hanya tanggal start.
func (s *Store) SaveReachReport(ctx context.Context, youtubeChannelID, reportID string, start, end, createTime time.Time, rows []ReachDay) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Hapus hanya tanggal yang benar-benar diganti laporan ini.
	// Periode laporan harian Google mulai tengah malam Pacific
	// (07.00/08.00 UTC), jadi rentang tanggal UTC start..end akan
	// ikut menghapus hari berikutnya; diproses terbaru dulu, itu
	// menghapus data yang baru saja dimasukkan laporan lebih baru.
	dates := map[string]bool{}
	for _, row := range rows {
		if row.Date != "" {
			dates[row.Date] = true
		}
	}
	if len(dates) == 0 && !start.IsZero() {
		dates[start.UTC().Format("2006-01-02")] = true
	}
	for date := range dates {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM reach_daily
			WHERE youtube_channel_id = ? AND date = ?`,
			youtubeChannelID, date); err != nil {
			return err
		}
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO reach_daily (youtube_channel_id, video_id, date, impressions, clicks)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(youtube_channel_id, video_id, date)
		DO UPDATE SET impressions = excluded.impressions, clicks = excluded.clicks`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, row := range rows {
		if row.VideoID == "" || row.Date == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, youtubeChannelID, row.VideoID, row.Date,
			row.Impressions, row.Clicks); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO reach_reports (report_id, youtube_channel_id, start_time, end_time, create_time, processed_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(report_id) DO UPDATE SET processed_at = excluded.processed_at`,
		reportID, youtubeChannelID, formatTimeOrEmpty(start), formatTimeOrEmpty(end),
		formatTimeOrEmpty(createTime), formatTime(time.Now())); err != nil {
		return err
	}
	return tx.Commit()
}

func formatTimeOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return formatTime(t)
}

// ReachAggregates menjumlahkan impressions + clicks per video untuk
// channel pada rentang tanggal inklusif [startDate, endDate].
func (s *Store) ReachAggregates(ctx context.Context, youtubeChannelID, startDate, endDate string) (map[string]ReachAggregate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT video_id, SUM(impressions), SUM(clicks)
		FROM reach_daily
		WHERE youtube_channel_id = ? AND date >= ? AND date <= ?
		GROUP BY video_id`, youtubeChannelID, startDate, endDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ReachAggregate{}
	for rows.Next() {
		var videoID string
		var impressions sql.NullInt64
		var clicks sql.NullFloat64
		if err := rows.Scan(&videoID, &impressions, &clicks); err != nil {
			return nil, err
		}
		out[videoID] = ReachAggregate{Impressions: impressions.Int64, Clicks: clicks.Float64}
	}
	return out, rows.Err()
}

// ReachHasData melaporkan channel ini sudah punya data reach sama
// sekali (laporan pertama sudah diproses). False berarti kolom
// impressions masih menunggu laporan pertama Reporting API.
func (s *Store) ReachHasData(ctx context.Context, youtubeChannelID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM reach_reports WHERE youtube_channel_id = ?`,
		youtubeChannelID).Scan(&n)
	return n > 0, err
}
