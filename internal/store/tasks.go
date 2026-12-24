package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Status tugas unggahan. Tiga status tengah (mengambil, mengupload,
// memasang_thumbnail) dipakai worker Task 4; di Task 3 tugas hanya
// dibuat sebagai antre dan bisa dibatalkan/diubah jadwalnya/diualangi
// sebelum worker menyentuhnya.
const (
	TaskQueued         = "antre"
	TaskFetching       = "mengambil"
	TaskUploading      = "mengupload"
	TaskThumbnail      = "memasang_thumbnail"
	TaskDone           = "selesai"
	TaskFailed         = "gagal"
	TaskCancelled      = "dibatalkan"
	TaskNeedsAttention = "perlu_perhatian"
)

// MinPublishLead adalah jarak minimal jadwal tayang dari sekarang agar
// tugas layak dibuat/diedit/diualangi. Lapisan web memakai nilai yang
// sama untuk pesan validasi; store menegakkannya lagi secara atomik
// pada RetryTask dan penyambungan kembali tugas yatim.
const MinPublishLead = 60 * time.Minute

// ErrDuplicateTask dikembalikan bila file Drive yang sama sudah punya
// tugas aktif/selesai/perlu_perhatian di channel yang sama (indeks
// unik parsial migrasi v3+v4, yang v4 berdasarkan snapshot
// youtube_channel_id sehingga tetap berlaku lintas putus/taut ulang).
// Tugas gagal/dibatalkan tidak memblokir: file yang sama boleh
// dibuatkan tugas baru.
var ErrDuplicateTask = errors.New("file ini sudah punya tugas aktif atau selesai di channel tersebut")

// ErrLinkNotConnected dikembalikan bila channel yang dirujuk sudah
// tidak ada atau statusnya bukan terhubung pada saat store menulis
// (mis. tautan diputus di antara validasi form dan penyimpanan). Ini
// konflik yang bisa dijelaskan ke pengguna, bukan galat server.
var ErrLinkNotConnected = errors.New("channel tugas ini sudah tidak terhubung")

// ErrTaskNotEligible dikembalikan bila RetryTask ditolak karena
// syarat kelayakan atomiknya tidak terpenuhi: tugas yatim (channel
// diputus), channel tidak terhubung, atau jadwal tayang sudah kurang
// dari MinPublishLead lagi.
var ErrTaskNotEligible = errors.New("tugas belum layak diulangi: tautan channel atau jadwal tayangnya belum memenuhi syarat")

// ErrTaskState dikembalikan bila transisi status tidak sah dari status
// tugas sekarang, mis. membatalkan tugas yang sedang diupload worker
// atau mengulangi tugas yang masih antre.
var ErrTaskState = errors.New("status tugas tidak memungkinkan tindakan ini")

// Task adalah satu tugas unggahan terjadwal. ChannelID/CreatedBy
// bernilai 0 bila baris asalnya sudah dihapus (ON DELETE SET NULL);
// ChannelTitle adalah snapshot saat tugas dibuat. File Drive dirujuk
// link berbagi anyone-with-link (ID + resource key), tanpa akun Drive.
type Task struct {
	ID        int64
	ChannelID int64
	// YouTubeChannelID adalah snapshot identitas channel saat tugas
	// dibuat; tetap ada sesudah channel diputus (ChannelID menjadi 0)
	// dan menjadi kunci anti-duplikat + penyambungan kembali.
	YouTubeChannelID string
	ChannelTitle     string
	OwnerUserID      int64 // akun pemilik history; 0 bila akun terhapus
	// Resource key link berbagi (bila link membawanya) untuk video
	// dan thumbnail; kosong untuk link anyone-with-link biasa.
	DriveVideoFileID          string
	DriveVideoResourceKey     string
	DriveThumbnailFileID      string
	DriveThumbnailResourceKey string
	Title                     string
	Description               string
	Tags                      []string
	CategoryID                string
	MadeForKids               bool
	ContainsSynthetic         bool
	PublishAt                 time.Time // selalu UTC
	Timezone                  string    // label zona pilihan pembuat: WIB/WITA/WIT
	Status                    string
	ProgressPercent           int
	YouTubeVideoID            string
	StudioURL                 string
	ErrorMessage              string
	CreatedBy                 int64
	CreatedByUsername         string
	CreatedAt                 time.Time
	UpdatedAt                 time.Time

	// Kolom worker (migrasi v5). URI sesi upload sengaja TIDAK ada di
	// struct ini: ia rahasia dan hanya dibaca worker lewat
	// TaskUploadSession, agar tidak ikut terbawa ke lapisan tampilan.
	UploadOffset    int64 // byte yang sudah diakui sesi YouTube
	DriveSize       int64 // ukuran file video dari metadata Drive; 0 = belum diketahui
	DriveMime       string
	DriveMD5        string
	Attempts        int // percobaan beruntun tanpa kemajuan (reset saat offset maju/diualangi manual)
	NextAttemptAt   time.Time
	StartedAt       time.Time
	FinishedAt      time.Time
	SyncedPublishAt time.Time // publishAt terakhir yang dikirim ke YouTube; nol = belum
	ThumbnailDone   bool

	// Playlist pilihan pembuat tugas (migrasi v9). Mode "" tanpa
	// playlist, "existing" playlist yang sudah ada, "new" buat baru
	// bernama PlaylistTitle dengan PlaylistPrivacy. Status
	// ""/pending/done/failed; PlaylistID terisi untuk existing dan
	// sesudah playlist baru berhasil dibuat worker.
	PlaylistMode    string
	PlaylistID      string
	PlaylistTitle   string
	PlaylistPrivacy string
	PlaylistStatus  string
	PlaylistError   string
}

// NewTask adalah masukan pembuatan tugas yang sudah divalidasi lapisan web.
type NewTask struct {
	ChannelID                 int64
	DriveVideoFileID          string
	DriveVideoResourceKey     string
	DriveThumbnailFileID      string
	DriveThumbnailResourceKey string
	Title                     string
	Description               string
	Tags                      []string
	CategoryID                string
	MadeForKids               bool
	ContainsSynthetic         bool
	PublishAt                 time.Time
	Timezone                  string
	CreatedBy                 int64
	PlaylistMode              string
	PlaylistID                string
	PlaylistTitle             string
	PlaylistPrivacy           string
}

const taskColumns = `t.id, t.channel_id, t.youtube_channel_id, t.channel_title, t.owner_user_id,
	t.drive_video_file_id, t.drive_video_resource_key,
	t.drive_thumbnail_file_id, t.drive_thumbnail_resource_key,
	t.title, t.description, t.tags, t.category_id, t.made_for_kids,
	t.contains_synthetic, t.publish_at, t.timezone, t.status,
	t.progress_percent, t.youtube_video_id, t.studio_url, t.error_message,
	t.created_by, COALESCE(u.username, ''), t.created_at, t.updated_at,
	t.upload_offset, t.drive_size, t.drive_mime, t.drive_md5, t.attempts,
	t.next_attempt_at, t.started_at, t.finished_at, t.synced_publish_at,
	t.thumbnail_done, t.playlist_mode, t.playlist_id, t.playlist_title,
	t.playlist_privacy, t.playlist_status, t.playlist_error`

const taskFrom = ` FROM tasks t LEFT JOIN users u ON u.id = t.created_by`

func scanTask(row interface{ Scan(...any) error }) (Task, error) {
	var task Task
	var channelID, ownerID, createdBy sql.NullInt64
	var tagsRaw, publishAt, created, updated string
	var madeForKids, synthetic, thumbnailDone int
	var nextAttempt, started, finished, synced sql.NullString
	err := row.Scan(&task.ID, &channelID, &task.YouTubeChannelID, &task.ChannelTitle, &ownerID,
		&task.DriveVideoFileID, &task.DriveVideoResourceKey,
		&task.DriveThumbnailFileID, &task.DriveThumbnailResourceKey,
		&task.Title, &task.Description, &tagsRaw, &task.CategoryID,
		&madeForKids, &synthetic, &publishAt, &task.Timezone, &task.Status,
		&task.ProgressPercent, &task.YouTubeVideoID, &task.StudioURL,
		&task.ErrorMessage, &createdBy, &task.CreatedByUsername,
		&created, &updated,
		&task.UploadOffset, &task.DriveSize, &task.DriveMime, &task.DriveMD5,
		&task.Attempts, &nextAttempt, &started, &finished, &synced,
		&thumbnailDone, &task.PlaylistMode, &task.PlaylistID,
		&task.PlaylistTitle, &task.PlaylistPrivacy, &task.PlaylistStatus,
		&task.PlaylistError)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	task.ChannelID = channelID.Int64
	task.OwnerUserID = ownerID.Int64
	task.CreatedBy = createdBy.Int64
	task.MadeForKids = madeForKids != 0
	task.ContainsSynthetic = synthetic != 0
	task.PublishAt = parseTime(publishAt)
	task.CreatedAt = parseTime(created)
	task.UpdatedAt = parseTime(updated)
	task.NextAttemptAt = parseNullTime(nextAttempt)
	task.StartedAt = parseNullTime(started)
	task.FinishedAt = parseNullTime(finished)
	task.SyncedPublishAt = parseNullTime(synced)
	task.ThumbnailDone = thumbnailDone != 0
	if tagsRaw != "" {
		// Tag rusak di DB tidak boleh menjatuhkan daftar tugas;
		// tampilkan kosong saja (penulisnya hanya kode ini).
		_ = json.Unmarshal([]byte(tagsRaw), &task.Tags)
	}
	if task.Tags == nil {
		task.Tags = []string{}
	}
	return task, nil
}

// CreateTask menyisipkan tugas baru berstatus antre. Kelayakan
// channel diperiksa atomik di dalam INSERT ... SELECT: baris hanya
// masuk bila channel pilihan masih ada dan berstatus terhubung pada
// saat penulisan, jadi putus tautan yang balapan dengan submit form
// menghasilkan ErrLinkNotConnected, bukan tugas yatim atau galat FK.
// Snapshot identitas channel diambil dari baris tautan itu sendiri.
// Duplikat aktif (channel + file sama, termasuk lintas putus/taut
// ulang lewat snapshot) dikembalikan sebagai ErrDuplicateTask.
func (s *Store) CreateTask(ctx context.Context, in NewTask) (Task, error) {
	tags := in.Tags
	if tags == nil {
		tags = []string{}
	}
	tagsJSON, err := json.Marshal(tags)
	if err != nil {
		return Task{}, err
	}
	now := formatTime(time.Now())
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO tasks (channel_id, youtube_channel_id, channel_title,
			owner_user_id, drive_video_file_id, drive_video_resource_key,
			drive_thumbnail_file_id, drive_thumbnail_resource_key,
			title, description, tags, category_id, made_for_kids,
			contains_synthetic, publish_at, timezone, status,
			progress_percent, created_by, created_at, updated_at,
			playlist_mode, playlist_id, playlist_title, playlist_privacy,
			playlist_status)
		SELECT c.id, c.youtube_channel_id, c.title,
			COALESCE(c.owner_user_id, ?),
			?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?,
			?, ?, ?, ?,
			CASE WHEN ? = '' THEN '' ELSE 'pending' END
		FROM channels c
		WHERE c.id = ? AND c.status = ?`,
		in.CreatedBy, in.DriveVideoFileID, in.DriveVideoResourceKey,
		in.DriveThumbnailFileID, in.DriveThumbnailResourceKey,
		in.Title, in.Description, string(tagsJSON), in.CategoryID,
		boolInt(in.MadeForKids), boolInt(in.ContainsSynthetic),
		formatTime(in.PublishAt), in.Timezone, TaskQueued, in.CreatedBy,
		now, now, in.PlaylistMode, in.PlaylistID, in.PlaylistTitle,
		in.PlaylistPrivacy, in.PlaylistMode, in.ChannelID, StatusConnected)
	if err != nil {
		if isUniqueViolation(err) {
			return Task{}, ErrDuplicateTask
		}
		if isForeignKeyViolation(err) {
			return Task{}, ErrLinkNotConnected
		}
		return Task{}, err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return Task{}, ErrLinkNotConnected
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Task{}, err
	}
	return s.TaskByID(ctx, id)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// isUniqueViolation mengenali pelanggaran indeks unik SQLite dari pesan
// error driver (modernc.org/sqlite tidak mengekspos kode terstruktur
// yang stabil untuk ini).
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func isForeignKeyViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed")
}

// TaskByID mencari tugas berdasarkan ID.
func (s *Store) TaskByID(ctx context.Context, id int64) (Task, error) {
	return scanTask(s.db.QueryRowContext(ctx,
		`SELECT `+taskColumns+taskFrom+` WHERE t.id = ?`, id))
}

// TaskFilter menyaring daftar tugas server-side: OwnerUserID > 0
// membatasi ke history akun itu (pengguna selalu dibatasi ini; admin
// memakainya sebagai filter per akun), ChannelID > 0 filter per
// channel (admin). Nol berarti tanpa saringan (admin saja).
type TaskFilter struct {
	OwnerUserID int64
	ChannelID   int64
}

// ListTasks mengembalikan tugas untuk dashboard: yang sedang diproses
// worker dulu, lalu antre/perlu perhatian/gagal, riwayat
// selesai/dibatalkan terakhir; di dalam grup aktivitas terbaru dulu.
func (s *Store) ListTasks(ctx context.Context, filter TaskFilter) ([]Task, error) {
	query := `SELECT ` + taskColumns + taskFrom
	var conditions []string
	var args []any
	if filter.OwnerUserID > 0 {
		conditions = append(conditions, `t.owner_user_id = ?`)
		args = append(args, filter.OwnerUserID)
	}
	if filter.ChannelID > 0 {
		conditions = append(conditions, `t.channel_id = ?`)
		args = append(args, filter.ChannelID)
	}
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, ` AND `)
	}
	query += `
		ORDER BY CASE t.status
			WHEN 'mengambil' THEN 0
			WHEN 'mengupload' THEN 0
			WHEN 'memasang_thumbnail' THEN 0
			WHEN 'antre' THEN 1
			WHEN 'perlu_perhatian' THEN 2
			WHEN 'gagal' THEN 3
			ELSE 4
		END, t.updated_at DESC, t.id DESC
		LIMIT 200`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

// beforeUploadStatuses adalah status yang masih boleh dibatalkan /
// diubah jadwalnya: worker belum (atau tidak lagi) mengupload dan
// belum ada video YouTube hasil. Syarat youtube_video_id kosong
// diperiksa terpisah di query transisi.
const beforeUploadStatuses = `('antre', 'perlu_perhatian', 'gagal')`

// retryProgressExpr adalah progress yang dipertahankan saat tugas
// diantrekan ulang (Ulangi manual maupun sambung-otomatis): video
// sudah ada = 100, offset sesi yang sudah diakui Google dihitung
// dari ukuran Drive, selain itu 0. Mengulangi tugas tidak
// mengembalikan tampilan ke 0 padahal upload dilanjutkan dari byte
// terakhir / tahap thumbnail.
const retryProgressExpr = `CASE
		WHEN youtube_video_id <> '' THEN 100
		WHEN drive_size > 0 AND upload_offset >= drive_size THEN 100
		WHEN drive_size > 0 THEN upload_offset * 100 / drive_size
		ELSE 0 END`

// CancelTask membatalkan tugas yang videonya belum ada di YouTube,
// termasuk saat worker sedang mengambil/mengupload: worker memeriksa
// status di batas chunk dan berhenti bersih, sesi resumable-nya
// ditinggal (API YouTube tidak bisa membatalkan sesi) dan URI sesi
// dihapus dari DB. Transisi atomik lewat WHERE status +
// youtube_video_id kosong: begitu video tercatat, pembatalan kalah
// dan ErrTaskState dikembalikan. Balapan terakhir — chunk final
// berhasil di Google tepat sebelum pembatalan tercatat — ditangani
// RecordTaskYouTubeVideo yang mengubah tugas dibatalkan ber-video
// menjadi perlu_perhatian, bukan menyembunyikan video itu.
// Pengecualian: tugas gagal/perlu_perhatian yang videonya sudah
// tercatat boleh dibatalkan operator (mis. video terhapus di Studio
// dan operator memilih membuat tugas baru); membatalkan tidak
// menghapus video di YouTube, hanya melepas tugas ini dan membuka
// cek duplikat file yang sama.
func (s *Store) CancelTask(ctx context.Context, id int64) error {
	now := formatTime(time.Now())
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, error_message = '',
			upload_session_uri_enc = '', next_attempt_at = NULL,
			finished_at = ?, updated_at = ?
		WHERE id = ? AND status IN ('antre', 'mengambil', 'mengupload',
				'memasang_thumbnail', 'perlu_perhatian', 'gagal')
			AND (youtube_video_id = ''
				OR status IN ('gagal', 'perlu_perhatian'))`,
		TaskCancelled, now, now, id)
	return transitionResult(res, err)
}

// UpdateTaskSchedule mengubah jadwal tayang tugas sebelum upload.
// Status tidak berubah: tugas perlu_perhatian/gagal tetap perlu
// diulangi manual sesudah jadwalnya diperbaiki. Tugas gagal/
// perlu_perhatian yang videonya sudah terupload (mis. gagal thumbnail)
// boleh juga diubah jadwalnya — tanpa itu tugas ber-youtube_video_id
// yang jadwalnya lewat buntu: tidak bisa dibatalkan, tidak bisa
// diulangi. Worker yang melanjutkan tugas semacam itu wajib
// menyinkronkan jadwal baru ke YouTube (lihat known-issues).
func (s *Store) UpdateTaskSchedule(ctx context.Context, id int64, publishAt time.Time, timezone string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET publish_at = ?, timezone = ?, updated_at = ?
		WHERE id = ? AND status IN `+beforeUploadStatuses+`
			AND (youtube_video_id = '' OR status IN ('gagal', 'perlu_perhatian'))`,
		formatTime(publishAt), timezone, formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// RetryTask mengembalikan tugas gagal/perlu_perhatian ke antrean,
// hanya bila semua syarat kelayakan terpenuhi atomik dalam UPDATE yang
// sama: channel_id tidak NULL (bukan yatim), channel masih ada dan
// berstatus terhubung, dan publish_at tidak
// lebih awal dari earliestPublishAt (pemanggil meneruskan
// sekarang+MinPublishLead). Putus tautan yang balapan dengan tombol
// Ulangi menghasilkan ErrTaskNotEligible, bukan tugas antre yatim.
// Mengantrekan ulang bisa menabrak indeks unik parsial bila file yang
// sama sudah dibuatkan tugas aktif lain sesudah tugas ini gagal —
// itu ErrDuplicateTask. Status yang memang tidak bisa diulangi
// menghasilkan ErrTaskState.
func (s *Store) RetryTask(ctx context.Context, id int64, earliestPublishAt time.Time) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, progress_percent = `+retryProgressExpr+`,
			error_message = '', attempts = 0, next_attempt_at = NULL,
			finished_at = NULL, updated_at = ?
		WHERE id = ? AND (status IN ('gagal', 'perlu_perhatian')
				OR (status = 'selesai' AND playlist_status = 'failed'))
			AND channel_id IS NOT NULL
			AND (publish_at >= ?
				-- Selesai + playlist gagal: jadwal lewat tidak
				-- memblokir, yang diulang hanya playlist.
				-- Perlu perhatian ber-video tetap wajib
				-- perbaiki jadwal dulu.
				OR (status = 'selesai' AND playlist_status = 'failed'))
			AND (owner_user_id IS NULL OR EXISTS (
				SELECT 1 FROM users WHERE users.id = tasks.owner_user_id
					AND users.active = 1))
			AND NOT EXISTS (SELECT 1 FROM channels
				JOIN users ON users.id = channels.owner_user_id
				WHERE channels.id = tasks.channel_id AND users.active = 0)
			AND EXISTS (SELECT 1 FROM channels
				WHERE channels.id = tasks.channel_id AND channels.status = ?)`,
		TaskQueued, formatTime(time.Now()), id, formatTime(earliestPublishAt),
		StatusConnected)
	if err != nil && isUniqueViolation(err) {
		return ErrDuplicateTask
	}
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	// 0 baris: bedakan status yang memang tidak bisa diulangi dari
	// syarat kelayakan (tautan/jadwal) yang tidak terpenuhi.
	var status string
	err = s.db.QueryRowContext(ctx,
		`SELECT status FROM tasks WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTaskState
	}
	if err != nil {
		return err
	}
	if status != TaskFailed && status != TaskNeedsAttention && status != TaskDone {
		return ErrTaskState
	}
	return ErrTaskNotEligible
}

// RecordTaskYouTubeVideo mencatat video YouTube hasil upload worker
// (Task 4) segera sesudah chunk final diakui Google. Sesudah ini
// tugas tidak bisa dibatalkan dari panel, karena videonya sudah ada
// di YouTube; sesi resumable selesai jadi URI-nya dihapus. Bila tugas
// keburu dibatalkan tepat sebelum chunk final diakui, statusnya
// diubah menjadi perlu_perhatian (bukan tetap dibatalkan) agar video
// yang sudah terlanjur ada tidak tersembunyi dan file yang sama
// tidak bisa dibuatkan tugas duplikat.
func (s *Store) RecordTaskYouTubeVideo(ctx context.Context, id int64, youtubeVideoID, studioURL string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET youtube_video_id = ?, studio_url = ?,
			upload_session_uri_enc = '',
			upload_offset = CASE WHEN drive_size > 0 THEN drive_size ELSE upload_offset END,
			progress_percent = 100,
			status = CASE WHEN status = 'dibatalkan'
				THEN 'perlu_perhatian' ELSE status END,
			error_message = CASE WHEN status = 'dibatalkan'
				THEN 'Video sudah terlanjur terupload ke YouTube tepat sebelum tugas dibatalkan. Periksa video ini di YouTube Studio; hapus di sana bila memang tidak jadi dipakai.'
				ELSE error_message END,
			finished_at = CASE WHEN status = 'dibatalkan'
				THEN NULL ELSE finished_at END,
			updated_at = ?
		WHERE id = ?`,
		youtubeVideoID, studioURL, formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// UpdateTaskStatus mencatat status/progress/error dari worker (Task 4)
// dan dipakai tes untuk mensimulasikan tugas yang sedang diproses.
func (s *Store) UpdateTaskStatus(ctx context.Context, id int64, status string, progressPercent int, errorMessage string) error {
	if progressPercent < 0 {
		progressPercent = 0
	}
	if progressPercent > 100 {
		progressPercent = 100
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = ?, progress_percent = ?,
			error_message = ?, updated_at = ?
		WHERE id = ?`,
		status, progressPercent, errorMessage, formatTime(time.Now()), id)
	return transitionResult(res, err)
}

// transitionResult memetakan hasil UPDATE transisi: 0 baris berarti
// status sekarang tidak mengizinkan transisi (atau tugas tidak ada;
// pemanggil membedakan lewat TaskByID lebih dulu).
func transitionResult(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrTaskState
	}
	return nil
}

// --- Penyambungan kembali tugas yatim saat channel ditautkan ulang ---
//
// Memutuskan channel membuat channel_id tugas menjadi NULL (ON DELETE
// SET NULL). Snapshot identitas migrasi v4 membuat tugas itu dikenali
// lagi saat channel yang sama ditautkan ulang: tugas
// antre/gagal/perlu_perhatian yatim disambung ke baris channel baru di
// dalam transaksi UpsertChannel. Tugas perlu_perhatian yang channelnya
// lengkap+terhubung dan jadwalnya masih layak langsung kembali antre;
// yang belum layak tetap perlu_perhatian dengan pesan jalan keluar
// (perbaiki jadwal, lalu Ulangi — yang kini berfungsi karena tugas
// sudah tersambung). Tugas gagal disambung tetapi tidak diantrekan
// otomatis: kegagalan lain (kuota, jaringan) tetap butuh keputusan
// manual lewat Ulangi. Riwayat selesai/dibatalkan tidak disambung;
// snapshot-nya cukup untuk anti-duplikat.

const reattachableStatuses = `('antre', 'gagal', 'perlu_perhatian')`

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func idArgs(ids []int64) []any {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}

func orphanTaskIDs(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// autoQueueReattached mengantrekan tugas perlu_perhatian yang baru
// tersambung bila channel lengkap+terhubung dan jadwal masih minimal
// MinPublishLead lagi. Tugas yang tidak memenuhi syarat dibiarkan
// perlu_perhatian.
func autoQueueReattached(ctx context.Context, tx *sql.Tx, ids []int64, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{TaskQueued, formatTime(now)}
	args = append(args, idArgs(ids)...)
	args = append(args, formatTime(now.Add(MinPublishLead)), StatusConnected)
	_, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = ?, progress_percent = `+retryProgressExpr+`,
			error_message = '', attempts = 0, next_attempt_at = NULL,
			finished_at = NULL, updated_at = ?
		WHERE id IN (`+placeholders(len(ids))+`)
			AND status = 'perlu_perhatian'
			AND channel_id IS NOT NULL
			AND publish_at >= ?
			AND (owner_user_id IS NULL OR EXISTS (
				SELECT 1 FROM users WHERE users.id = tasks.owner_user_id
					AND users.active = 1))
			AND NOT EXISTS (SELECT 1 FROM channels
				JOIN users ON users.id = channels.owner_user_id
				WHERE channels.id = tasks.channel_id AND users.active = 0)
			AND EXISTS (SELECT 1 FROM channels
				WHERE channels.id = tasks.channel_id AND channels.status = ?)`,
		args...)
	return err
}

// markReattachedNeedsAttention memperbarui pesan tugas yang sudah
// tersambung tetapi belum bisa antre, agar jalan keluarnya jelas
// (bukan lagi "batalkan lalu buat baru").
func markReattachedNeedsAttention(ctx context.Context, tx *sql.Tx, ids []int64, message string, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{message, formatTime(now)}
	args = append(args, idArgs(ids)...)
	_, err := tx.ExecContext(ctx, `
		UPDATE tasks SET error_message = ?, updated_at = ?
		WHERE id IN (`+placeholders(len(ids))+`)
			AND status = 'perlu_perhatian'`, args...)
	return err
}

func reattachChannelOrphans(ctx context.Context, tx *sql.Tx, ch Channel, now time.Time) error {
	if ch.YouTubeChannelID == "" {
		return nil
	}
	ids, err := orphanTaskIDs(ctx, tx, `
		SELECT id FROM tasks
		WHERE channel_id IS NULL AND youtube_channel_id = ?
			AND status IN `+reattachableStatuses, ch.YouTubeChannelID)
	if err != nil || len(ids) == 0 {
		return err
	}
	// History tugas mengikuti pemilik channel yang tersambung kembali.
	args := []any{ch.ID, ch.Title, ch.OwnerUserID, formatTime(now)}
	args = append(args, idArgs(ids)...)
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET channel_id = ?, channel_title = ?,
			owner_user_id = ?, updated_at = ?
		WHERE id IN (`+placeholders(len(ids))+`)`, args...); err != nil {
		return err
	}
	if err := autoQueueReattached(ctx, tx, ids, now); err != nil {
		return err
	}
	return markReattachedNeedsAttention(ctx, tx, ids,
		"Channel tugas ini sudah tersambung kembali. Periksa jadwal tayangnya, lalu ulangi tugas ini.",
		now)
}

// activeTaskStatuses adalah status tugas yang belum jadi riwayat:
// antre, gagal, perlu_perhatian (termasuk yang ditahan karena akun
// nonaktif/jadwal mepet), dan yang sedang diproses worker. Riwayat
// selesai/dibatalkan tidak ikut berpindah pemilik.
const activeTaskStatuses = `('antre', 'gagal', 'perlu_perhatian',
	'mengambil', 'mengupload', 'memasang_thumbnail')`

// transferActiveChannelTasks memindahkan pemilik history tugas aktif
// satu channel ke pemilik channel yang baru dipasangkan, beserta log
// aktivitas tugas-tugas itu, dalam transaksi penautan yang sama.
// Tanpa ini tugas yang dibuat admin untuk channel legacy tanpa owner
// (owner tugas = admin) tetap milik admin sesudah channel dipasangkan
// ke akun lain, sehingga menonaktifkan akun pemilik channel tidak
// menahan upload ke channel-nya. Tugas yatim yang baru tersambung
// kembali (reattachChannelOrphans) sudah ber-channel_id channel ini,
// jadi ikut terpindah log-nya di sini.
func transferActiveChannelTasks(ctx context.Context, tx *sql.Tx, ch Channel, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE activity_log SET user_id = ?
		WHERE task_id IN (SELECT id FROM tasks
			WHERE channel_id = ? AND status IN `+activeTaskStatuses+`)`,
		ch.OwnerUserID, ch.ID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE tasks SET owner_user_id = ?, updated_at = ?
		WHERE channel_id = ? AND status IN `+activeTaskStatuses+`
			AND (owner_user_id IS NULL OR owner_user_id <> ?)`,
		ch.OwnerUserID, formatTime(now), ch.ID, ch.OwnerUserID)
	return err
}
