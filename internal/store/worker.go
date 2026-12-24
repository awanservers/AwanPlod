package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Metode store khusus worker unggahan (Task 4). Semua transisi worker
// dijaga WHERE status IN status-proses: bila pengguna membatalkan
// tugas di tengah jalan, tulisan worker berikutnya mengenai 0 baris
// dan mengembalikan ErrTaskState, bukan menimpa status dibatalkan.
// Worker memperlakukan ErrTaskState sebagai "berhenti bersih".

const processingStatuses = `('mengambil', 'mengupload', 'memasang_thumbnail')`

// ClaimNextTask mengambil tugas antre tertua (FIFO menurut waktu
// buat) yang waktu coba-lagi-nya sudah tiba, dan mengubahnya menjadi
// mengambil secara atomik dalam satu UPDATE ... RETURNING: dua
// pemanggil bersamaan tidak bisa mengklaim tugas yang sama.
// attempts naik di sini; kemajuan upload (offset maju) meresetnya
// lagi lewat SaveUploadProgress, jadi attempts menghitung kegagalan
// beruntun tanpa kemajuan.
func (s *Store) ClaimNextTask(ctx context.Context, now time.Time) (Task, bool, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		UPDATE tasks SET status = ?, attempts = attempts + 1,
			started_at = COALESCE(started_at, ?),
			next_attempt_at = NULL, error_message = '', updated_at = ?
		WHERE id = (SELECT id FROM tasks
				WHERE status = ? AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
				ORDER BY created_at ASC, id ASC LIMIT 1)
			AND status = ?
		RETURNING id`,
		TaskFetching, formatTime(now), formatTime(now),
		TaskQueued, formatTime(now), TaskQueued).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}
	task, err := s.TaskByID(ctx, id)
	return task, err == nil, err
}

// ReconcileProcessingTasks mengembalikan tugas yang tertinggal di
// status proses (proses sebelumnya mati/restart di tengah streaming)
// ke antrean. Sesi upload + offset + youtube_video_id dipertahankan,
// jadi worker melanjutkan, bukan mengulang dari nol. Dipanggil sekali
// saat worker mulai; asumsi v0.1 satu proses server (lihat
// known-issues).
func (s *Store) ReconcileProcessingTasks(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, next_attempt_at = NULL, updated_at = ?
		WHERE status IN `+processingStatuses,
		TaskQueued, formatTime(now))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TaskUploadSession membaca URI sesi resumable terenkripsi + offset
// terakhir yang diakui Google. Hanya worker yang boleh memanggil ini;
// URI sesi adalah kredensial kemampuan dan tidak boleh tampil/log.
func (s *Store) TaskUploadSession(ctx context.Context, id int64) (sessionURIEnc string, offset int64, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT upload_session_uri_enc, upload_offset FROM tasks WHERE id = ?`, id).
		Scan(&sessionURIEnc, &offset)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	return sessionURIEnc, offset, err
}

// SaveUploadSession menyimpan sesi resumable baru (terenkripsi) beserta
// publishAt yang dikirim pada videos.insert sesi itu. Offset kembali
// ke 0 karena sesi baru belum menerima byte apa pun.
func (s *Store) SaveUploadSession(ctx context.Context, id int64, sessionURIEnc string, syncedPublishAt time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET upload_session_uri_enc = ?, upload_offset = 0,
			progress_percent = 0, synced_publish_at = ?, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		sessionURIEnc, formatTime(syncedPublishAt), formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// ClearUploadSession membuang sesi resumable (kedaluwarsa 404, file
// Drive berubah, atau publishAt sesi sudah lewat) agar percobaan
// berikutnya memulai sesi baru dari awal.
func (s *Store) ClearUploadSession(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET upload_session_uri_enc = '', upload_offset = 0,
			progress_percent = 0, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// ResetTaskForReupload mengosongkan catatan video YouTube yang
// ternyata sudah terhapus di Studio (404 saat sinkron jadwal/
// thumbnail) agar worker mengupload ulang dari link Drive pada
// pemrosesan yang sama. Playlist yang sudah dibuat ID-nya
// dipertahankan, statusnya kembali menunggu.
func (s *Store) ResetTaskForReupload(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET youtube_video_id = '', studio_url = '',
			synced_publish_at = NULL, upload_session_uri_enc = '',
			upload_offset = 0, progress_percent = 0, thumbnail_done = 0,
			playlist_status = '', playlist_error = '', attempts = 0,
			updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// SaveDriveMetadata mencatat ukuran/MIME file video dari metadata
// link berbagi sebelum streaming dimulai.
func (s *Store) SaveDriveMetadata(ctx context.Context, id, size int64, mime string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET drive_size = ?, drive_mime = ?,
			updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		size, mime, formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// SaveUploadProgress mencatat offset yang diakui Google + persen
// progress untuk dashboard, sekaligus status tahap (mengambil/
// mengupload/memasang_thumbnail). Offset yang maju mereset attempts:
// batas retry hanya untuk kegagalan beruntun tanpa kemajuan.
func (s *Store) SaveUploadProgress(ctx context.Context, id int64, status string, offset, size int64, progressed bool) error {
	progress := 0
	if size > 0 {
		progress = int(offset * 100 / size)
		if progress > 100 {
			progress = 100
		}
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, upload_offset = ?,
			progress_percent = ?,
			attempts = CASE WHEN ? THEN 0 ELSE attempts END,
			updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		status, offset, progress, boolInt(progressed), formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// SetWorkerStage mengubah status tahap worker tanpa mengubah offset,
// mis. masuk memasang_thumbnail sesudah video tercatat. Tugas yang
// videonya sudah ada progress-nya 100 (byte selesai; tahap akhir
// tinggal thumbnail/sinkron jadwal).
func (s *Store) SetWorkerStage(ctx context.Context, id int64, status string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?,
			progress_percent = CASE WHEN youtube_video_id <> ''
				THEN 100 ELSE progress_percent END,
			updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		status, formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// MarkScheduleSynced mencatat publishAt yang baru saja berhasil
// dikirim ke YouTube lewat videos.update.
func (s *Store) MarkScheduleSynced(ctx context.Context, id int64, publishAt time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET synced_publish_at = ?, attempts = 0, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		formatTime(publishAt), formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// MarkThumbnailDone mencatat thumbnail sudah terpasang agar ulangi
// berikutnya tidak memasangnya lagi.
func (s *Store) MarkThumbnailDone(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET thumbnail_done = 1, attempts = 0, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// MarkTaskDone menyelesaikan tugas: video terupload terjadwal dan
// thumbnail (bila ada) terpasang.
func (s *Store) MarkTaskDone(ctx context.Context, id int64, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, progress_percent = 100,
			error_message = '', upload_session_uri_enc = '',
			next_attempt_at = NULL, finished_at = ?, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		TaskDone, formatTime(now), formatTime(now), id)
	return transitionResult(res, err)
}

// MarkTaskFailed menggagalkan tugas dengan pesan bahasa manusia.
// Sesi + offset dipertahankan agar tombol Ulangi melanjutkan dari
// byte terakhir, bukan dari nol.
func (s *Store) MarkTaskFailed(ctx context.Context, id int64, message string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, error_message = ?,
			next_attempt_at = NULL, finished_at = ?, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		TaskFailed, message, formatTime(now), formatTime(now), id)
	return transitionResult(res, err)
}

// MarkTaskNeedsAttention menahan tugas untuk campur tangan manusia
// (jadwal mepet, kuota habis, tautan mati). Tidak di-retry otomatis.
func (s *Store) MarkTaskNeedsAttention(ctx context.Context, id int64, message string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, error_message = ?,
			next_attempt_at = NULL, finished_at = NULL, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		TaskNeedsAttention, message, formatTime(now), id)
	return transitionResult(res, err)
}

// RequeueTaskForRetry mengembalikan tugas ke antrean sesudah kegagalan
// sementara (jaringan/5xx), dengan waktu coba lagi berikutnya.
// Pesan kegagalan terakhir tetap tampil di dashboard selama menunggu.
func (s *Store) RequeueTaskForRetry(ctx context.Context, id int64, message string, nextAttemptAt, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, error_message = ?,
			next_attempt_at = ?, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		TaskQueued, message, formatTime(nextAttemptAt), formatTime(now), id)
	return transitionResult(res, err)
}

// SavePlaylistID mencatat ID playlist yang baru dibuat worker sebelum
// item dimasukkan, agar retry tidak membuat playlist dobel.
func (s *Store) SavePlaylistID(ctx context.Context, id int64, playlistID string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET playlist_id = ?, playlist_status = 'pending',
			playlist_error = '', attempts = 0, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		playlistID, formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// MarkPlaylistDone mencatat video sudah masuk playlist.
func (s *Store) MarkPlaylistDone(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET playlist_status = 'done', playlist_error = '',
			attempts = 0, updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// MarkPlaylistFailed mencatat kegagalan playlist tanpa menggagalkan
// tugas: video tetap selesai terjadwal, playlist bisa diulangi manual.
func (s *Store) MarkPlaylistFailed(ctx context.Context, id int64, message string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET playlist_status = 'failed', playlist_error = ?,
			updated_at = ?
		WHERE id = ? AND status IN `+processingStatuses,
		message, formatTime(time.Now()), id)
	return transitionResult(res, err)
}
