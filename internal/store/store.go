// Package store adalah lapisan SQLite AwanPlod: migrasi idempoten serta
// query pengguna, sesi, dan pengaturan.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Peran pengguna.
const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
)

// ErrNotFound dikembalikan bila baris yang dicari tidak ada.
var ErrNotFound = errors.New("tidak ditemukan")

// ErrAlreadySetup dikembalikan bila admin pertama sudah dibuat.
var ErrAlreadySetup = errors.New("admin pertama sudah dibuat")

// ErrUsernameTaken dikembalikan bila nama pengguna sudah dipakai
// (perbandingan tidak peka huruf besar/kecil).
var ErrUsernameTaken = errors.New("nama pengguna sudah dipakai")

// User adalah satu akun panel.
type User struct {
	ID             int64
	Username       string
	PasswordHash   string
	Role           string
	Active         bool
	SessionVersion int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Store membungkus koneksi SQLite.
type Store struct {
	db *sql.DB
}

// migrations adalah daftar migrasi berurutan; indeks+1 adalah versinya.
// Migrasi baru ditambahkan di akhir, tidak mengubah yang lama.
var migrations = []string{
	// v1: pengguna, sesi, pengaturan. Tabel channel/tugas menyusul task berikut.
	`
CREATE TABLE users (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	username        TEXT NOT NULL COLLATE NOCASE UNIQUE,
	password_hash   TEXT NOT NULL,
	role            TEXT NOT NULL CHECK (role IN ('admin', 'operator')),
	session_version INTEGER NOT NULL DEFAULT 1,
	created_at      TEXT NOT NULL,
	updated_at      TEXT NOT NULL
);
CREATE TABLE sessions (
	id              TEXT PRIMARY KEY,
	user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	session_version INTEGER NOT NULL,
	created_at      TEXT NOT NULL,
	expires_at      TEXT NOT NULL
);
CREATE INDEX idx_sessions_user_id ON sessions(user_id);
CREATE TABLE settings (
	key        TEXT PRIMARY KEY,
	value      TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`,
	// v2: kredensial OAuth Google, channel YouTube tertaut, akun Drive
	// tertaut, dan state OAuth sekali pakai. Client Secret dan refresh
	// token tersimpan terenkripsi (AES-256-GCM, lihat internal/secretbox).
	`
CREATE TABLE google_credentials (
	id                INTEGER PRIMARY KEY CHECK (id = 1),
	client_id         TEXT NOT NULL,
	client_secret_enc TEXT NOT NULL,
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL
);
CREATE TABLE channels (
	id                 INTEGER PRIMARY KEY AUTOINCREMENT,
	youtube_channel_id TEXT NOT NULL UNIQUE,
	title              TEXT NOT NULL,
	refresh_token_enc  TEXT NOT NULL,
	status             TEXT NOT NULL DEFAULT 'terhubung'
		CHECK (status IN ('terhubung', 'perlu_taut_ulang', 'bermasalah')),
	last_checked_at    TEXT,
	last_error         TEXT NOT NULL DEFAULT '',
	created_at         TEXT NOT NULL,
	updated_at         TEXT NOT NULL
);
CREATE TABLE drive_accounts (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	google_account_id TEXT NOT NULL DEFAULT '',
	email             TEXT NOT NULL DEFAULT '',
	display_name      TEXT NOT NULL DEFAULT '',
	refresh_token_enc TEXT NOT NULL,
	status            TEXT NOT NULL DEFAULT 'terhubung'
		CHECK (status IN ('terhubung', 'perlu_taut_ulang', 'bermasalah')),
	last_checked_at   TEXT,
	last_error        TEXT NOT NULL DEFAULT '',
	created_at        TEXT NOT NULL,
	updated_at        TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_drive_accounts_google_id
	ON drive_accounts(google_account_id) WHERE google_account_id <> '';
CREATE UNIQUE INDEX idx_drive_accounts_email
	ON drive_accounts(email) WHERE email <> '';
CREATE TABLE oauth_states (
	state_hash   TEXT PRIMARY KEY,
	session_id   TEXT NOT NULL,
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	purpose      TEXT NOT NULL CHECK (purpose IN ('channel', 'drive')),
	redirect_uri TEXT NOT NULL,
	expires_at   TEXT NOT NULL,
	created_at   TEXT NOT NULL
);
`,
	// v3: tugas unggahan terjadwal. channel_id/drive_account_id/created_by
	// ON DELETE SET NULL agar memutuskan tautan (mis. token bocor) tidak
	// terhalang tugas lama; judul channel + label Drive disimpan sebagai
	// snapshot agar riwayat tetap terbaca sesudah tautan diputus. Tugas
	// antre yang channel/Drive-nya diputus ditandai perlu_perhatian oleh
	// DeleteChannel/DeleteDriveAccount.
	//
	// Indeks unik parsial (channel_id, drive_video_file_id) hanya untuk
	// status aktif/selesai/perlu_perhatian: submit dobel ditolak, tetapi
	// tugas gagal/dibatalkan boleh dibuat ulang untuk file yang sama.
	`
CREATE TABLE tasks (
	id                      INTEGER PRIMARY KEY AUTOINCREMENT,
	channel_id              INTEGER REFERENCES channels(id) ON DELETE SET NULL,
	channel_title           TEXT NOT NULL DEFAULT '',
	drive_account_id        INTEGER REFERENCES drive_accounts(id) ON DELETE SET NULL,
	drive_label             TEXT NOT NULL DEFAULT '',
	drive_video_file_id     TEXT NOT NULL,
	drive_thumbnail_file_id TEXT NOT NULL DEFAULT '',
	title                   TEXT NOT NULL,
	description             TEXT NOT NULL DEFAULT '',
	tags                    TEXT NOT NULL DEFAULT '[]',
	category_id             TEXT NOT NULL,
	made_for_kids           INTEGER NOT NULL CHECK (made_for_kids IN (0, 1)),
	contains_synthetic      INTEGER NOT NULL CHECK (contains_synthetic IN (0, 1)),
	publish_at              TEXT NOT NULL,
	timezone                TEXT NOT NULL DEFAULT 'WIB'
		CHECK (timezone IN ('WIB', 'WITA', 'WIT')),
	status                  TEXT NOT NULL DEFAULT 'antre'
		CHECK (status IN ('antre', 'mengambil', 'mengupload',
			'memasang_thumbnail', 'selesai', 'gagal', 'dibatalkan',
			'perlu_perhatian')),
	progress_percent        INTEGER NOT NULL DEFAULT 0
		CHECK (progress_percent BETWEEN 0 AND 100),
	youtube_video_id        TEXT NOT NULL DEFAULT '',
	studio_url              TEXT NOT NULL DEFAULT '',
	error_message           TEXT NOT NULL DEFAULT '',
	created_by              INTEGER REFERENCES users(id) ON DELETE SET NULL,
	created_at              TEXT NOT NULL,
	updated_at              TEXT NOT NULL
);
CREATE UNIQUE INDEX idx_tasks_channel_file_aktif
	ON tasks(channel_id, drive_video_file_id)
	WHERE status IN ('antre', 'mengambil', 'mengupload',
		'memasang_thumbnail', 'selesai', 'perlu_perhatian');
CREATE INDEX idx_tasks_status_publish ON tasks(status, publish_at);
CREATE INDEX idx_tasks_created_by ON tasks(created_by);
`,
	// v4: snapshot identitas channel/Drive di tugas. channel_id menjadi
	// NULL saat tautan diputus, jadi indeks duplikat v3 (channel_id,
	// file) kehilangan jejak: tugas selesai lalu channel diputus dan
	// ditautkan ulang (baris channel baru) bisa dibuatkan duplikat file
	// yang sama. Snapshot youtube_channel_id membuat duplikat tetap
	// ditolak lintas putus/taut ulang, dan jadi kunci menyambung kembali
	// tugas yatim saat channel yang sama ditautkan ulang. Snapshot Drive
	// (permissionId + email) untuk penyambungan yang sama di sisi Drive.
	// Backfill dari baris yang masih tertaut; tugas yang sudah yatim
	// sebelum v4 snapshot-nya kosong dan tidak bisa dikenali lagi.
	// Indeks v3 dipertahankan untuk tugas bersnapshot kosong yang masih
	// menunjuk baris channel.
	`
ALTER TABLE tasks ADD COLUMN youtube_channel_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN drive_google_account_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN drive_email TEXT NOT NULL DEFAULT '';
UPDATE tasks SET youtube_channel_id = COALESCE(
	(SELECT youtube_channel_id FROM channels WHERE channels.id = tasks.channel_id), '')
	WHERE channel_id IS NOT NULL;
UPDATE tasks SET
	drive_google_account_id = COALESCE(
		(SELECT google_account_id FROM drive_accounts WHERE drive_accounts.id = tasks.drive_account_id), ''),
	drive_email = COALESCE(
		(SELECT email FROM drive_accounts WHERE drive_accounts.id = tasks.drive_account_id), '')
	WHERE drive_account_id IS NOT NULL;
CREATE UNIQUE INDEX idx_tasks_ytchannel_file_aktif
	ON tasks(youtube_channel_id, drive_video_file_id)
	WHERE youtube_channel_id <> '' AND status IN ('antre', 'mengambil',
		'mengupload', 'memasang_thumbnail', 'selesai', 'perlu_perhatian');
`,
	// v5: kolom worker streaming Drive→YouTube (Task 4). URI sesi
	// resumable YouTube adalah kredensial kemampuan (siapa pun yang
	// memegangnya bisa melanjutkan upload), jadi tersimpan terenkripsi
	// AES-256-GCM seperti refresh token dan tidak pernah masuk
	// tampilan/log. upload_offset + drive_size/mime/md5 membuat
	// restart melanjutkan dari byte terakhir yang diakui Google,
	// bukan dari nol. attempts/next_attempt_at mengatur retry backoff
	// kegagalan sementara; synced_publish_at adalah publishAt
	// terakhir yang benar-benar dikirim ke YouTube (insert sesi atau
	// videos.update) agar edit jadwal sesudah video terupload bisa
	// disinkronkan; thumbnail_done mencegah thumbnail dipasang ulang
	// saat ulangi hanya perlu menyinkronkan jadwal.
	`
ALTER TABLE tasks ADD COLUMN upload_session_uri_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN upload_offset INTEGER NOT NULL DEFAULT 0
	CHECK (upload_offset >= 0);
ALTER TABLE tasks ADD COLUMN drive_size INTEGER NOT NULL DEFAULT 0
	CHECK (drive_size >= 0);
ALTER TABLE tasks ADD COLUMN drive_mime TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN drive_md5 TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0
	CHECK (attempts >= 0);
ALTER TABLE tasks ADD COLUMN next_attempt_at TEXT;
ALTER TABLE tasks ADD COLUMN started_at TEXT;
ALTER TABLE tasks ADD COLUMN finished_at TEXT;
ALTER TABLE tasks ADD COLUMN synced_publish_at TEXT;
ALTER TABLE tasks ADD COLUMN thumbnail_done INTEGER NOT NULL DEFAULT 0
	CHECK (thumbnail_done IN (0, 1));
CREATE INDEX idx_tasks_antre_fifo ON tasks(status, next_attempt_at, created_at, id);
`,
	// v6: Drive beralih ke link berbagi anyone-with-link (keputusan
	// user 2026-12-22). Tabel drive_accounts (refresh token Drive)
	// dihapus tuntas, kolom tugas yang menunjuk akun Drive dibuang
	// lewat pembangunan ulang tabel tasks, resource key link berbagi
	// disimpan per tugas, dan oauth_states hanya menerima tujuan
	// channel. Data user/channel/tugas lama dipertahankan apa adanya;
	// tugas perlu_perhatian yang pesannya soal akun Drive diputus
	// diberi pesan jalan keluar baru (link berbagi + Ulangi).
	`
UPDATE tasks SET error_message =
	'File tugas ini sekarang diambil dari link berbagi Google Drive, bukan akun Drive tertaut. Pastikan file dibagikan sebagai siapa saja yang memiliki link, lalu ulangi tugas ini.'
	WHERE status = 'perlu_perhatian'
		AND error_message LIKE 'Akun Google Drive tugas ini sudah diputuskan%';
CREATE TABLE tasks_v6 (
	id                        INTEGER PRIMARY KEY AUTOINCREMENT,
	channel_id                INTEGER REFERENCES channels(id) ON DELETE SET NULL,
	channel_title             TEXT NOT NULL DEFAULT '',
	youtube_channel_id        TEXT NOT NULL DEFAULT '',
	drive_video_file_id       TEXT NOT NULL,
	drive_video_resource_key  TEXT NOT NULL DEFAULT '',
	drive_thumbnail_file_id   TEXT NOT NULL DEFAULT '',
	drive_thumbnail_resource_key TEXT NOT NULL DEFAULT '',
	title                     TEXT NOT NULL,
	description               TEXT NOT NULL DEFAULT '',
	tags                      TEXT NOT NULL DEFAULT '[]',
	category_id               TEXT NOT NULL,
	made_for_kids             INTEGER NOT NULL CHECK (made_for_kids IN (0, 1)),
	contains_synthetic        INTEGER NOT NULL CHECK (contains_synthetic IN (0, 1)),
	publish_at                TEXT NOT NULL,
	timezone                  TEXT NOT NULL DEFAULT 'WIB'
		CHECK (timezone IN ('WIB', 'WITA', 'WIT')),
	status                    TEXT NOT NULL DEFAULT 'antre'
		CHECK (status IN ('antre', 'mengambil', 'mengupload',
			'memasang_thumbnail', 'selesai', 'gagal', 'dibatalkan',
			'perlu_perhatian')),
	progress_percent          INTEGER NOT NULL DEFAULT 0
		CHECK (progress_percent BETWEEN 0 AND 100),
	youtube_video_id          TEXT NOT NULL DEFAULT '',
	studio_url                TEXT NOT NULL DEFAULT '',
	error_message             TEXT NOT NULL DEFAULT '',
	created_by                INTEGER REFERENCES users(id) ON DELETE SET NULL,
	created_at                TEXT NOT NULL,
	updated_at                TEXT NOT NULL,
	upload_session_uri_enc    TEXT NOT NULL DEFAULT '',
	upload_offset             INTEGER NOT NULL DEFAULT 0 CHECK (upload_offset >= 0),
	drive_size                INTEGER NOT NULL DEFAULT 0 CHECK (drive_size >= 0),
	drive_mime                TEXT NOT NULL DEFAULT '',
	drive_md5                 TEXT NOT NULL DEFAULT '',
	attempts                  INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
	next_attempt_at           TEXT,
	started_at                TEXT,
	finished_at               TEXT,
	synced_publish_at         TEXT,
	thumbnail_done            INTEGER NOT NULL DEFAULT 0 CHECK (thumbnail_done IN (0, 1))
);
INSERT INTO tasks_v6 (id, channel_id, channel_title, youtube_channel_id,
	drive_video_file_id, drive_thumbnail_file_id, title, description,
	tags, category_id, made_for_kids, contains_synthetic, publish_at,
	timezone, status, progress_percent, youtube_video_id, studio_url,
	error_message, created_by, created_at, updated_at,
	upload_session_uri_enc, upload_offset, drive_size, drive_mime,
	drive_md5, attempts, next_attempt_at, started_at, finished_at,
	synced_publish_at, thumbnail_done)
SELECT id, channel_id, channel_title, youtube_channel_id,
	drive_video_file_id, drive_thumbnail_file_id, title, description,
	tags, category_id, made_for_kids, contains_synthetic, publish_at,
	timezone, status, progress_percent, youtube_video_id, studio_url,
	error_message, created_by, created_at, updated_at,
	upload_session_uri_enc, upload_offset, drive_size, drive_mime,
	drive_md5, attempts, next_attempt_at, started_at, finished_at,
	synced_publish_at, thumbnail_done
FROM tasks;
DROP TABLE tasks;
ALTER TABLE tasks_v6 RENAME TO tasks;
CREATE UNIQUE INDEX idx_tasks_channel_file_aktif
	ON tasks(channel_id, drive_video_file_id)
	WHERE status IN ('antre', 'mengambil', 'mengupload',
		'memasang_thumbnail', 'selesai', 'perlu_perhatian');
CREATE INDEX idx_tasks_status_publish ON tasks(status, publish_at);
CREATE INDEX idx_tasks_created_by ON tasks(created_by);
CREATE UNIQUE INDEX idx_tasks_ytchannel_file_aktif
	ON tasks(youtube_channel_id, drive_video_file_id)
	WHERE youtube_channel_id <> '' AND status IN ('antre', 'mengambil',
		'mengupload', 'memasang_thumbnail', 'selesai', 'perlu_perhatian');
CREATE INDEX idx_tasks_antre_fifo ON tasks(status, next_attempt_at, created_at, id);
DROP TABLE drive_accounts;
CREATE TABLE oauth_states_v6 (
	state_hash   TEXT PRIMARY KEY,
	session_id   TEXT NOT NULL,
	user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	purpose      TEXT NOT NULL CHECK (purpose IN ('channel')),
	redirect_uri TEXT NOT NULL,
	expires_at   TEXT NOT NULL,
	created_at   TEXT NOT NULL
);
INSERT INTO oauth_states_v6 (state_hash, session_id, user_id, purpose,
	redirect_uri, expires_at, created_at)
SELECT state_hash, session_id, user_id, purpose,
	redirect_uri, expires_at, created_at
FROM oauth_states WHERE purpose = 'channel';
DROP TABLE oauth_states;
ALTER TABLE oauth_states_v6 RENAME TO oauth_states;
`,
	// v7: RBAC 1 akun = 1 channel (keputusan user 2026-12-22).
	// channels.owner_user_id UNIK parsial (satu channel satu pemilik,
	// satu akun satu channel; NULL = belum terikat, hanya admin yang
	// melihat). users.active untuk nonaktif akun. tasks.owner_user_id
	// adalah akun pemilik history tugas (pemilik channel saat tugas
	// dibuat). oauth_states.target_user_id mengikat akun tujuan
	// penautan (pengguna sendiri atau dipilih admin), user_id tetap
	// yang memulai. activity_log mencatat log per akun.
	// Data lama: channel tertua jadi milik admin pertama (channel
	// lain tanpa pemilik, tampil admin saja), tugas lama pemiliknya
	// pemilik channel-nya atau pembuatnya.
	`
ALTER TABLE users ADD COLUMN active INTEGER NOT NULL DEFAULT 1
	CHECK (active IN (0, 1));
ALTER TABLE channels ADD COLUMN owner_user_id INTEGER
	REFERENCES users(id) ON DELETE SET NULL;
UPDATE channels SET owner_user_id = (
	SELECT id FROM users WHERE role = 'admin' ORDER BY created_at, id LIMIT 1)
	WHERE id = (SELECT id FROM channels ORDER BY created_at, id LIMIT 1)
		AND EXISTS (SELECT 1 FROM users WHERE role = 'admin');
CREATE UNIQUE INDEX idx_channels_owner_user
	ON channels(owner_user_id) WHERE owner_user_id IS NOT NULL;
ALTER TABLE tasks ADD COLUMN owner_user_id INTEGER
	REFERENCES users(id) ON DELETE SET NULL;
UPDATE tasks SET owner_user_id = COALESCE(
	(SELECT owner_user_id FROM channels WHERE channels.id = tasks.channel_id),
	created_by);
CREATE INDEX idx_tasks_owner ON tasks(owner_user_id);
CREATE TABLE oauth_states_v7 (
	state_hash     TEXT PRIMARY KEY,
	session_id     TEXT NOT NULL,
	user_id        INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	target_user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	purpose        TEXT NOT NULL CHECK (purpose IN ('channel')),
	redirect_uri   TEXT NOT NULL,
	expires_at     TEXT NOT NULL,
	created_at     TEXT NOT NULL
);
INSERT INTO oauth_states_v7 (state_hash, session_id, user_id,
	target_user_id, purpose, redirect_uri, expires_at, created_at)
SELECT state_hash, session_id, user_id, user_id, purpose,
	redirect_uri, expires_at, created_at
FROM oauth_states;
DROP TABLE oauth_states;
ALTER TABLE oauth_states_v7 RENAME TO oauth_states;
CREATE TABLE activity_log (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id       INTEGER REFERENCES users(id) ON DELETE SET NULL,
	actor_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
	actor_label   TEXT NOT NULL DEFAULT '',
	action        TEXT NOT NULL,
	message       TEXT NOT NULL,
	task_id       INTEGER,
	channel_id    INTEGER,
	created_at    TEXT NOT NULL
);
CREATE INDEX idx_activity_log_user ON activity_log(user_id, created_at, id);
CREATE INDEX idx_activity_log_created ON activity_log(created_at, id);
`,
	// v8: API key Google Drive dihapus total (keputusan user
	// 2026-12-22). File link berbagi hanya diambil lewat endpoint
	// publik usercontent; nilai terenkripsi yang mungkin tersimpan
	// dibuang, data lain utuh.
	`
DELETE FROM settings WHERE key = 'drive_api_key_enc';
`,
	// v9: pilihan playlist per tugas. mode '' = tanpa playlist,
	// 'existing' = playlist_id + judul snapshot, 'new' = nama di
	// playlist_title + playlist_privacy, playlist_id diisi worker
	// sesudah playlist dibuat (sebelum item dimasukkan, agar retry
	// tidak membuat playlist dobel). status ''/pending/done/failed;
	// kegagalan playlist tidak menggagalkan upload video.
	`
ALTER TABLE tasks ADD COLUMN playlist_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN playlist_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN playlist_title TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN playlist_privacy TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN playlist_status TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN playlist_error TEXT NOT NULL DEFAULT '';
`,
	// v10: handle channel (@...) dari snippet.customUrl, untuk
	// verifikasi channel tujuan di menu Channel. Channel lama
	// kosong dulu; terisi saat Cek Ulang/tautkan ulang.
	`
ALTER TABLE channels ADD COLUMN handle TEXT NOT NULL DEFAULT '';
`,
	// v11: data harian impressions/CTR dari YouTube Reporting API
	// (channel_reach_basic_a1) untuk menu Laporan. reach_daily satu
	// baris per channel+video+tanggal; clicks disimpan (impressions
	// x CTR) agar CTR agregat rentang tertimbang impressions.
	// reach_reports mencatat file laporan yang sudah diproses agar
	// sinkronisasi tidak mengunduh ulang; backfill periode sama
	// dengan createTime lebih baru menggantikan data tanggal itu.
	`
CREATE TABLE reach_daily (
	youtube_channel_id TEXT NOT NULL,
	video_id           TEXT NOT NULL,
	date               TEXT NOT NULL,
	impressions        INTEGER NOT NULL DEFAULT 0 CHECK (impressions >= 0),
	clicks             REAL NOT NULL DEFAULT 0 CHECK (clicks >= 0),
	PRIMARY KEY (youtube_channel_id, video_id, date)
);
CREATE INDEX idx_reach_daily_channel_date ON reach_daily(youtube_channel_id, date);
CREATE TABLE reach_reports (
	report_id          TEXT PRIMARY KEY,
	youtube_channel_id TEXT NOT NULL,
	start_time         TEXT NOT NULL DEFAULT '',
	end_time           TEXT NOT NULL DEFAULT '',
	create_time        TEXT NOT NULL DEFAULT '',
	processed_at       TEXT NOT NULL
);
CREATE INDEX idx_reach_reports_channel ON reach_reports(youtube_channel_id);
`,
}

// Open membuka (membuat bila belum ada) database SQLite di dataDir/awanplod.db
// lalu menjalankan migrasi.
func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("membuat direktori data: %w", err)
	}
	path := filepath.Join(dataDir, "awanplod.db")
	dsn := "file:" + path +
		"?_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("membuka database: %w", err)
	}
	// Satu koneksi: menghindari "database is locked" antar goroutine dan
	// cukup untuk beban panel satu worker.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.Migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close menutup database.
func (s *Store) Close() error { return s.db.Close() }

// Ping memeriksa database masih bisa dihubungi (untuk /healthz).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Migrate menerapkan migrasi yang belum jalan. Aman dipanggil berulang kali.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at TEXT NOT NULL
		)`); err != nil {
		return fmt.Errorf("membuat tabel schema_migrations: %w", err)
	}
	for i, ddl := range migrations {
		version := i + 1
		var count int
		err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version).Scan(&count)
		if err != nil {
			return fmt.Errorf("memeriksa migrasi %d: %w", version, err)
		}
		if count > 0 {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("memulai migrasi %d: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			tx.Rollback()
			return fmt.Errorf("menerapkan migrasi %d: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			version, formatTime(time.Now())); err != nil {
			tx.Rollback()
			return fmt.Errorf("mencatat migrasi %d: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("menyelesaikan migrasi %d: %w", version, err)
		}
	}
	return nil
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func parseTime(raw string) time.Time {
	t, _ := time.Parse(time.RFC3339, raw)
	return t
}

func parseNullTime(raw sql.NullString) time.Time {
	if !raw.Valid {
		return time.Time{}
	}
	return parseTime(raw.String)
}

// CountUsers mengembalikan jumlah pengguna.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// CreateFirstAdmin membuat admin pertama hanya bila belum ada pengguna sama
// sekali. Pemeriksaan dan penyisipan dalam satu transaksi agar dua permintaan
// setup bersamaan tidak sama-sama berhasil.
func (s *Store) CreateFirstAdmin(ctx context.Context, username, passwordHash string) (User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()

	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return User{}, err
	}
	if n > 0 {
		return User{}, ErrAlreadySetup
	}
	now := formatTime(time.Now())
	res, err := tx.ExecContext(ctx, `
		INSERT INTO users (username, password_hash, role, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`, username, passwordHash, RoleAdmin, now, now)
	if err != nil {
		return User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, err
	}
	return s.UserByID(ctx, id)
}

// CreateUser membuat pengguna baru dengan peran tertentu. Nama yang
// sudah dipakai (tidak peka huruf) menghasilkan ErrUsernameTaken.
func (s *Store) CreateUser(ctx context.Context, username, passwordHash, role string) (User, error) {
	now := formatTime(time.Now())
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (username, password_hash, role, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`, username, passwordHash, role, now, now)
	if err != nil {
		if isUniqueViolation(err) {
			return User{}, ErrUsernameTaken
		}
		return User{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	return s.UserByID(ctx, id)
}

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var created, updated string
	var active int
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &active, &u.SessionVersion, &created, &updated)
	u.Active = active != 0
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	u.CreatedAt = parseTime(created)
	u.UpdatedAt = parseTime(updated)
	return u, nil
}

const userColumns = `id, username, password_hash, role, active, session_version, created_at, updated_at`

// UserByUsername mencari pengguna berdasarkan nama (tidak peka huruf besar/kecil).
func (s *Store) UserByUsername(ctx context.Context, username string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE username = ? COLLATE NOCASE`, username))
}

// UserByID mencari pengguna berdasarkan ID.
func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

// CreateSession menyimpan sesi baru. sessionID adalah hash token sesi,
// bukan token mentah dari cookie.
func (s *Store) CreateSession(ctx context.Context, sessionID string, user User, expiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, session_version, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`,
		sessionID, user.ID, user.SessionVersion, formatTime(time.Now()), formatTime(expiresAt))
	return err
}

// UserBySession mengembalikan pengguna pemilik sesi bila sesi ada, belum
// kedaluwarsa, dan session_version-nya masih cocok dengan pengguna
// (sesi lama sesudah pencabutan otomatis tidak berlaku).
func (s *Store) UserBySession(ctx context.Context, sessionID string) (User, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.role, u.active, u.session_version,
		       u.created_at, u.updated_at, s.expires_at, s.session_version
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id = ?`, sessionID)
	var u User
	var created, updated, expires string
	var sessionVersion, active int
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &active, &u.SessionVersion,
		&created, &updated, &expires, &sessionVersion)
	u.Active = active != 0
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	if sessionVersion != u.SessionVersion || !time.Now().Before(parseTime(expires)) {
		// Sesi dicabut/kedaluwarsa: bersihkan sekalian.
		s.DeleteSession(ctx, sessionID)
		return User{}, ErrNotFound
	}
	u.CreatedAt = parseTime(created)
	u.UpdatedAt = parseTime(updated)
	return u, nil
}

// DeleteSession mencabut satu sesi (logout).
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID)
	return err
}

// RevokeAllSessions mencabut semua sesi pengguna: menaikkan session_version
// dan menghapus baris sesi. Dipakai saat kata sandi diganti/direset.
func (s *Store) RevokeAllSessions(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE users SET session_version = session_version + 1, updated_at = ?
		WHERE id = ?`, formatTime(time.Now()), userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListUsers mengembalikan semua pengguna panel, admin lebih dulu lalu
// operator, masing-masing urut nama. Untuk halaman Pengaturan.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+userColumns+` FROM users
		ORDER BY CASE role WHEN 'admin' THEN 0 ELSE 1 END, username COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// DeleteOperator menghapus akun operator: sesinya ikut terhapus
// (ON DELETE CASCADE) dan tugas buatannya tetap ada dengan created_by
// NULL (ON DELETE SET NULL). Admin tidak bisa dihapus lewat jalur ini
// (peran dicek di SQL); ID admin/tidak ada menghasilkan ErrNotFound.
func (s *Store) DeleteOperator(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM users WHERE id = ? AND role = ?`, id, RoleOperator)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return err
		}
		return ErrNotFound
	}
	return nil
}

// UpdatePassword mengganti hash kata sandi pengguna dan mencabut semua
// sesinya dalam satu transaksi: kata sandi lama berhenti berlaku
// bersamaan dengan sesi lama, tidak ada jendela sesi lama masih hidup
// sesudah reset. ErrNotFound bila pengguna tidak ada.
func (s *Store) UpdatePassword(ctx context.Context, userID int64, passwordHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		UPDATE users SET password_hash = ?,
			session_version = session_version + 1, updated_at = ?
		WHERE id = ?`, passwordHash, formatTime(time.Now()), userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return err
		}
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// UserStats adalah ringkasan satu akun untuk menu Pengguna admin:
// channel terikat (1 akun = 1 channel) dan jumlah tugas miliknya.
type UserStats struct {
	User         User
	ChannelID    int64
	ChannelTitle string
	TaskCount    int
}

// ListUserStats mengembalikan semua akun beserta channel terikat dan
// jumlah tugasnya, admin lebih dulu lalu urut nama.
func (s *Store) ListUserStats(ctx context.Context) ([]UserStats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.role, u.active,
			u.session_version, u.created_at, u.updated_at,
			COALESCE(c.id, 0), COALESCE(c.title, ''),
			(SELECT COUNT(*) FROM tasks t WHERE t.owner_user_id = u.id)
		FROM users u LEFT JOIN channels c ON c.owner_user_id = u.id
		ORDER BY CASE u.role WHEN 'admin' THEN 0 ELSE 1 END,
			u.username COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stats []UserStats
	for rows.Next() {
		var st UserStats
		var active int
		var created, updated string
		if err := rows.Scan(&st.User.ID, &st.User.Username, &st.User.PasswordHash,
			&st.User.Role, &active, &st.User.SessionVersion, &created, &updated,
			&st.ChannelID, &st.ChannelTitle, &st.TaskCount); err != nil {
			return nil, err
		}
		st.User.Active = active != 0
		st.User.CreatedAt = parseTime(created)
		st.User.UpdatedAt = parseTime(updated)
		stats = append(stats, st)
	}
	return stats, rows.Err()
}

// SetUserActive mengaktifkan/menonaktifkan akun. Nonaktif: semua sesi
// dicabut dalam transaksi yang sama dan tugas antre milik akun —
// owner tugas maupun owner channel-nya (owner tugas bisa admin/NULL
// untuk channel legacy yang baru dipasangkan) — ditahan
// perlu_perhatian (worker tidak upload atas nama akun nonaktif;
// tugas yang sedang streaming ditahan worker di batas chunk). Aktif
// lagi: tugas yang ditahan karena nonaktif dan jadwalnya masih layak
// langsung kembali antre, asal owner tugas dan owner channel sama-
// sama aktif (atau tidak ada); sisanya bisa diulangi manual.
// ErrNotFound bila akun tidak ada.
func (s *Store) SetUserActive(ctx context.Context, userID int64, active bool, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		UPDATE users SET active = ?, updated_at = ? WHERE id = ?`,
		boolInt(active), formatTime(now), userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return err
		}
		return ErrNotFound
	}
	if !active {
		if _, err := tx.ExecContext(ctx, `
			UPDATE users SET session_version = session_version + 1 WHERE id = ?`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = 'perlu_perhatian',
				error_message = 'Akun pemilik tugas ini sedang dinonaktifkan admin, jadi upload ditahan. Sesudah akun diaktifkan lagi, tugas ini bisa dilanjutkan/di ulangi.',
				updated_at = ?
			WHERE status = 'antre' AND (owner_user_id = ? OR EXISTS (
				SELECT 1 FROM channels
				WHERE channels.id = tasks.channel_id
					AND channels.owner_user_id = ?))`,
			formatTime(now), userID, userID); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = 'antre', error_message = '',
				attempts = 0, next_attempt_at = NULL, finished_at = NULL,
				updated_at = ?
			WHERE status = 'perlu_perhatian'
				AND error_message LIKE 'Akun pemilik tugas ini sedang dinonaktifkan%'
				AND (owner_user_id = ? OR EXISTS (
					SELECT 1 FROM channels
					WHERE channels.id = tasks.channel_id
						AND channels.owner_user_id = ?))
				AND (owner_user_id IS NULL OR EXISTS (
					SELECT 1 FROM users WHERE users.id = tasks.owner_user_id
						AND users.active = 1))
				AND NOT EXISTS (SELECT 1 FROM channels
					JOIN users ON users.id = channels.owner_user_id
					WHERE channels.id = tasks.channel_id AND users.active = 0)
				AND channel_id IS NOT NULL AND publish_at >= ?
				AND EXISTS (SELECT 1 FROM channels
					WHERE channels.id = tasks.channel_id AND channels.status = 'terhubung')`,
			formatTime(now), userID, userID,
			formatTime(now.Add(MinPublishLead))); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetSetting membaca satu pengaturan; ErrNotFound bila belum ada.
func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return value, err
}

// SetSetting menyimpan satu pengaturan (tambah atau perbarui).
func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, formatTime(time.Now()))
	return err
}
