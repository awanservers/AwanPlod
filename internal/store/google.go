package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Status koneksi channel tertaut.
const (
	// StatusConnected: refresh token terakhir divalidasi berhasil.
	StatusConnected = "terhubung"
	// StatusNeedsRelink: izin Google mati (invalid_grant / kredensial
	// diganti); admin harus menautkan ulang.
	StatusNeedsRelink = "perlu_taut_ulang"
	// StatusProblem: validasi terakhir gagal karena sebab lain
	// (jaringan, kuota, channel hilang); coba cek ulang.
	StatusProblem = "bermasalah"
)

// Tujuan penautan OAuth. Hanya channel: file Drive diambil dari
// link berbagi anyone-with-link, tanpa penautan akun Drive.
const (
	PurposeChannel = "channel"
)

// GoogleCredentials adalah Client ID + Client Secret terenkripsi milik
// project Google Cloud khusus AwanPlod. ClientSecretEnc tidak pernah
// ditampilkan balik; dekripsi hanya di server saat memanggil Google.
type GoogleCredentials struct {
	ClientID        string
	ClientSecretEnc string
	UpdatedAt       time.Time
}

// GoogleCredentials membaca kredensial OAuth; ErrNotFound bila belum diisi.
func (s *Store) GoogleCredentials(ctx context.Context) (GoogleCredentials, error) {
	var creds GoogleCredentials
	var updated string
	err := s.db.QueryRowContext(ctx, `
		SELECT client_id, client_secret_enc, updated_at
		FROM google_credentials WHERE id = 1`).Scan(&creds.ClientID, &creds.ClientSecretEnc, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return GoogleCredentials{}, ErrNotFound
	}
	if err != nil {
		return GoogleCredentials{}, err
	}
	creds.UpdatedAt = parseTime(updated)
	return creds, nil
}

// SaveGoogleCredentials menyimpan (atau memperbarui) kredensial OAuth.
// Pemanggil mengenkripsi secret lebih dulu; bila admin mengosongkan
// field secret saat edit, pemanggil meneruskan ciphertext lama.
func (s *Store) SaveGoogleCredentials(ctx context.Context, clientID, clientSecretEnc string) error {
	now := formatTime(time.Now())
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO google_credentials (id, client_id, client_secret_enc, created_at, updated_at)
		VALUES (1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			client_id = excluded.client_id,
			client_secret_enc = excluded.client_secret_enc,
			updated_at = excluded.updated_at`,
		clientID, clientSecretEnc, now, now)
	return err
}

// ErrUserAlreadyHasChannel: akun tujuan sudah terikat channel lain
// (1 akun = 1 channel); admin harus memutuskan ikatan lama dulu.
var ErrUserAlreadyHasChannel = errors.New("akun ini sudah terikat satu channel")

// ErrChannelOwnedByOther: channel sudah dimiliki akun lain.
var ErrChannelOwnedByOther = errors.New("channel ini sudah dimiliki akun lain")

// Channel adalah satu channel YouTube tertaut. RefreshTokenEnc hanya
// untuk server; jangan pernah masuk template/log. OwnerUserID 0
// berarti belum terikat akun (hanya admin yang melihat).
type Channel struct {
	ID               int64
	YouTubeChannelID string
	Title            string
	OwnerUserID      int64
	OwnerUsername    string
	RefreshTokenEnc  string
	Status           string
	LastCheckedAt    time.Time // nol bila belum pernah dicek
	LastError        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

const channelColumns = `c.id, c.youtube_channel_id, c.title, c.owner_user_id,
	COALESCE(u.username, ''), c.refresh_token_enc,
	c.status, c.last_checked_at, c.last_error, c.created_at, c.updated_at`
const channelFrom = ` FROM channels c LEFT JOIN users u ON u.id = c.owner_user_id`

func scanChannel(row interface{ Scan(...any) error }) (Channel, error) {
	var ch Channel
	var lastChecked sql.NullString
	var ownerID sql.NullInt64
	var created, updated string
	err := row.Scan(&ch.ID, &ch.YouTubeChannelID, &ch.Title, &ownerID,
		&ch.OwnerUsername, &ch.RefreshTokenEnc,
		&ch.Status, &lastChecked, &ch.LastError, &created, &updated)
	ch.OwnerUserID = ownerID.Int64
	if errors.Is(err, sql.ErrNoRows) {
		return Channel{}, ErrNotFound
	}
	if err != nil {
		return Channel{}, err
	}
	if lastChecked.Valid {
		ch.LastCheckedAt = parseTime(lastChecked.String)
	}
	ch.CreatedAt = parseTime(created)
	ch.UpdatedAt = parseTime(updated)
	return ch, nil
}

// UpsertChannel menyimpan channel hasil penautan untuk akun pemilik
// ownerUserID (wajib > 0), menegakkan 1 akun = 1 channel di dalam
// transaksi yang sama dengan indeks unik parsial owner_user_id:
//   - akun yang sudah punya channel lain -> ErrUserAlreadyHasChannel;
//   - channel yang sudah dimiliki akun lain -> ErrChannelOwnedByOther;
//   - channel yang sama ditautkan ulang pemiliknya (atau channel
//     belum terikat dipasangkan admin) memperbarui judul + token dan
//     mengembalikan status terhubung.
//
// Tugas yatim milik channel ini disambung kembali dalam transaksi
// yang sama (lihat reattachChannelOrphans), dan history/log tugas
// aktif channel ini berpindah ke pemilik baru (lihat
// transferActiveChannelTasks) agar penonaktifan akun pemilik channel
// ikut menahan tugas-tugas itu.
func (s *Store) UpsertChannel(ctx context.Context, youtubeChannelID, title, refreshTokenEnc string, ownerUserID int64) (Channel, error) {
	if ownerUserID <= 0 {
		return Channel{}, ErrUserAlreadyHasChannel
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Channel{}, err
	}
	defer tx.Rollback()
	// Akun tujuan sudah punya channel lain?
	var ownedID int64
	var ownedYT string
	err = tx.QueryRowContext(ctx,
		`SELECT id, youtube_channel_id FROM channels WHERE owner_user_id = ?`, ownerUserID).
		Scan(&ownedID, &ownedYT)
	if err == nil && ownedYT != youtubeChannelID {
		return Channel{}, ErrUserAlreadyHasChannel
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Channel{}, err
	}
	// Channel ini sudah dimiliki akun lain?
	var existingOwner sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT owner_user_id FROM channels WHERE youtube_channel_id = ?`, youtubeChannelID).
		Scan(&existingOwner)
	if err == nil && existingOwner.Valid && existingOwner.Int64 != ownerUserID {
		return Channel{}, ErrChannelOwnedByOther
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Channel{}, err
	}
	nowTime := time.Now()
	now := formatTime(nowTime)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO channels (youtube_channel_id, title, owner_user_id, refresh_token_enc,
			status, last_checked_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?)
		ON CONFLICT(youtube_channel_id) DO UPDATE SET
			title = excluded.title,
			owner_user_id = excluded.owner_user_id,
			refresh_token_enc = excluded.refresh_token_enc,
			status = excluded.status,
			last_checked_at = excluded.last_checked_at,
			last_error = '',
			updated_at = excluded.updated_at`,
		youtubeChannelID, title, ownerUserID, refreshTokenEnc, StatusConnected, now, now, now); err != nil {
		if isUniqueViolation(err) {
			return Channel{}, ErrUserAlreadyHasChannel
		}
		return Channel{}, err
	}
	ch, err := scanChannel(tx.QueryRowContext(ctx,
		`SELECT `+channelColumns+channelFrom+` WHERE c.youtube_channel_id = ?`, youtubeChannelID))
	if err != nil {
		return Channel{}, err
	}
	if err := reattachChannelOrphans(ctx, tx, ch, nowTime); err != nil {
		return Channel{}, err
	}
	if err := transferActiveChannelTasks(ctx, tx, ch, nowTime); err != nil {
		return Channel{}, err
	}
	if err := tx.Commit(); err != nil {
		return Channel{}, err
	}
	return ch, nil
}

// ListChannels mengembalikan semua channel tertaut, terlama dulu.
func (s *Store) ListChannels(ctx context.Context) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+channelColumns+channelFrom+` ORDER BY c.created_at, c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var channels []Channel
	for rows.Next() {
		ch, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		channels = append(channels, ch)
	}
	return channels, rows.Err()
}

// ChannelByID mencari channel berdasarkan ID lokal.
func (s *Store) ChannelByID(ctx context.Context, id int64) (Channel, error) {
	return scanChannel(s.db.QueryRowContext(ctx,
		`SELECT `+channelColumns+channelFrom+` WHERE c.id = ?`, id))
}

// ChannelByOwner mencari channel terikat satu akun; ErrNotFound bila
// akun belum punya channel.
func (s *Store) ChannelByOwner(ctx context.Context, ownerUserID int64) (Channel, error) {
	return scanChannel(s.db.QueryRowContext(ctx,
		`SELECT `+channelColumns+channelFrom+` WHERE c.owner_user_id = ?`, ownerUserID))
}

// DeleteChannel menghapus channel beserta refresh token lokalnya.
// Mengembalikan ErrNotFound bila baris sudah tidak ada. Tugas antre
// milik channel ini ditandai perlu_perhatian (channel_id menjadi NULL
// lewat ON DELETE SET NULL) agar tidak diam-diam terlewat worker;
// tugas selesai/dibatalkan adalah riwayat dan tidak diubah, tugas
// gagal tetap gagal (disambung kembali saat channel yang sama
// ditautkan ulang, lalu diulangi manual).
func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = 'perlu_perhatian',
			error_message = 'Channel YouTube tugas ini sudah diputuskan dari AwanPlod. Tautkan ulang channel yang sama agar tugas ini tersambung kembali, lalu ulangi bila belum kembali antre.',
			updated_at = ?
		WHERE channel_id = ? AND status = 'antre'`, formatTime(time.Now()), id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM channels WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// UpdateChannelStatus mencatat hasil validasi koneksi terakhir.
func (s *Store) UpdateChannelStatus(ctx context.Context, id int64, status, lastError string) error {
	now := formatTime(time.Now())
	_, err := s.db.ExecContext(ctx, `
		UPDATE channels SET status = ?, last_error = ?, last_checked_at = ?, updated_at = ?
		WHERE id = ?`, status, lastError, now, now, id)
	return err
}

// UpdateChannelTitle memperbarui judul channel dari Google.
func (s *Store) UpdateChannelTitle(ctx context.Context, id int64, title string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE channels SET title = ?, updated_at = ? WHERE id = ?`,
		title, formatTime(time.Now()), id)
	return err
}

// UpdateChannelRefreshToken mengganti refresh token terenkripsi satu
// channel, mis. saat Google merotasi refresh token pada refresh.
func (s *Store) UpdateChannelRefreshToken(ctx context.Context, id int64, refreshTokenEnc string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE channels SET refresh_token_enc = ?, updated_at = ? WHERE id = ?`,
		refreshTokenEnc, formatTime(time.Now()), id)
	return err
}

// MarkAllGoogleNeedsRelink menandai semua channel perlu ditautkan
// ulang, mis. sesudah Client ID diganti (refresh token lama
// diterbitkan untuk client lain dan tidak akan bisa dipakai lagi).
func (s *Store) MarkAllGoogleNeedsRelink(ctx context.Context, reason string) error {
	now := formatTime(time.Now())
	_, err := s.db.ExecContext(ctx, `
		UPDATE channels SET status = ?, last_error = ?, updated_at = ?`,
		StatusNeedsRelink, reason, now)
	return err
}

// settingDriveAPIKeyEnc adalah kunci settings untuk API key Google
// Drive terenkripsi (jalur utama unduhan link berbagi). Nilai yang
// tersimpan adalah ciphertext AES-256-GCM, tidak pernah plaintext.
const settingDriveAPIKeyEnc = "drive_api_key_enc"

// DriveAPIKeyEnc membaca API key Drive terenkripsi; ErrNotFound bila
// admin belum mengisinya (unduhan memakai fallback usercontent).
func (s *Store) DriveAPIKeyEnc(ctx context.Context) (string, error) {
	return s.GetSetting(ctx, settingDriveAPIKeyEnc)
}

// SaveDriveAPIKeyEnc menyimpan API key Drive yang sudah dienkripsi
// pemanggil.
func (s *Store) SaveDriveAPIKeyEnc(ctx context.Context, enc string) error {
	return s.SetSetting(ctx, settingDriveAPIKeyEnc, enc)
}

// DeleteDriveAPIKey menghapus API key Drive tersimpan; unduhan link
// berbagi kembali memakai fallback usercontent.
func (s *Store) DeleteDriveAPIKey(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, settingDriveAPIKeyEnc)
	return err
}

// OAuthState adalah state penautan yang sedang berjalan. Hanya hash
// state yang disimpan; state mentah hanya ada di URL Google dan
// ingatan browser admin selama alur berjalan.
type OAuthState struct {
	SessionID string // hash token sesi yang memulai penautan
	// UserID adalah yang memulai (pengguna sendiri atau admin);
	// TargetUserID adalah akun yang akan memiliki channel. Keduanya
	// terikat server-side di state, tidak bisa dimanipulasi callback.
	UserID       int64
	TargetUserID int64
	Purpose      string // PurposeChannel
	RedirectURI  string
	ExpiresAt    time.Time
}

// CreateOAuthState menyimpan state baru dan menyapu state kedaluwarsa.
func (s *Store) CreateOAuthState(ctx context.Context, stateHash string, state OAuthState) error {
	now := time.Now()
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM oauth_states WHERE expires_at <= ?`, formatTime(now)); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO oauth_states (state_hash, session_id, user_id,
			target_user_id, purpose, redirect_uri, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		stateHash, state.SessionID, state.UserID, state.TargetUserID,
		state.Purpose, state.RedirectURI, formatTime(state.ExpiresAt),
		formatTime(now))
	return err
}

// ConsumeOAuthState mengambil state lalu menghapusnya dalam satu
// transaksi: state hanya bisa dipakai sekali, berhasil atau gagal.
// ErrNotFound berarti state tidak dikenal / sudah pernah dipakai.
func (s *Store) ConsumeOAuthState(ctx context.Context, stateHash string) (OAuthState, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return OAuthState{}, err
	}
	defer tx.Rollback()

	var state OAuthState
	var expires string
	err = tx.QueryRowContext(ctx, `
		SELECT session_id, user_id, target_user_id, purpose, redirect_uri, expires_at
		FROM oauth_states WHERE state_hash = ?`, stateHash).
		Scan(&state.SessionID, &state.UserID, &state.TargetUserID, &state.Purpose, &state.RedirectURI, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthState{}, ErrNotFound
	}
	if err != nil {
		return OAuthState{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM oauth_states WHERE state_hash = ?`, stateHash); err != nil {
		return OAuthState{}, err
	}
	if err := tx.Commit(); err != nil {
		return OAuthState{}, err
	}
	state.ExpiresAt = parseTime(expires)
	return state, nil
}
