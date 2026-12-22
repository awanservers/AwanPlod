package store

import (
	"context"
	"database/sql"
	"time"
)

// ActivityEntry adalah satu baris log aktivitas per akun. UserID
// adalah akun pemilik history (0 = tidak terikat akun, mis. login
// gagal nama tak dikenal); ActorUserID/ActorLabel adalah pelakunya
// (pengguna sendiri, admin yang memasangkan channel, atau worker).
// Message bahasa manusia satu baris; tidak boleh memuat secret,
// token, atau secret lain.
type ActivityEntry struct {
	ID          int64
	UserID      int64
	Username    string // nama akun pemilik history, kosong bila UserID 0/terhapus
	ActorUserID int64
	ActorLabel  string
	Action      string
	Message     string
	TaskID      int64
	ChannelID   int64
	CreatedAt   time.Time
}

// LogActivity mencatat satu entri log. Pemanggil memperlakukannya
// best-effort: kegagalan mencatat log tidak menggagalkan tindakan
// utamanya, tetapi error dikembalikan agar bisa dicatat di log server.
func (s *Store) LogActivity(ctx context.Context, entry ActivityEntry) error {
	var userID, actorID, taskID, channelID any
	if entry.UserID > 0 {
		userID = entry.UserID
	}
	if entry.ActorUserID > 0 {
		actorID = entry.ActorUserID
	}
	if entry.TaskID > 0 {
		taskID = entry.TaskID
	}
	if entry.ChannelID > 0 {
		channelID = entry.ChannelID
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO activity_log (user_id, actor_user_id, actor_label,
			action, message, task_id, channel_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, actorID, entry.ActorLabel, entry.Action, entry.Message,
		taskID, channelID, formatTime(time.Now()))
	return err
}

// ListActivity mengembalikan log terbaru dulu. userID > 0 membatasi
// ke history akun itu saja (filter server-side untuk pengguna dan
// filter admin); 0 berarti semua (khusus admin di lapisan web).
func (s *Store) ListActivity(ctx context.Context, userID int64, limit int) ([]ActivityEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	query := `
		SELECT a.id, a.user_id, COALESCE(u.username, ''), a.actor_user_id,
			a.actor_label, a.action, a.message, a.task_id, a.channel_id,
			a.created_at
		FROM activity_log a LEFT JOIN users u ON u.id = a.user_id`
	var args []any
	if userID > 0 {
		query += ` WHERE a.user_id = ?`
		args = append(args, userID)
	}
	query += ` ORDER BY a.created_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []ActivityEntry
	for rows.Next() {
		var entry ActivityEntry
		var uid, actorID, taskID, channelID sql.NullInt64
		var created string
		if err := rows.Scan(&entry.ID, &uid, &entry.Username, &actorID,
			&entry.ActorLabel, &entry.Action, &entry.Message, &taskID,
			&channelID, &created); err != nil {
			return nil, err
		}
		entry.UserID = uid.Int64
		entry.ActorUserID = actorID.Int64
		entry.TaskID = taskID.Int64
		entry.ChannelID = channelID.Int64
		entry.CreatedAt = parseTime(created)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
