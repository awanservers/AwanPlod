// Package googleauth adalah satu-satunya jalur menukar refresh token
// tersimpan menjadi access token Google, dipakai bersama halaman
// panel (cek koneksi) dan worker unggahan. Jalur ini yang memvalidasi
// scope respons refresh dan menyimpan refresh token hasil rotasi;
// jangan menukar refresh token di tempat lain, agar scope yang
// menyusut terdeteksi dan token rotasi tidak hilang (known-issues
// Task 2).
package googleauth

import (
	"context"
	"errors"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

// Refresher memegang dependensi jalur refresh token.
type Refresher struct {
	Store  *store.Store
	Box    *secretbox.Box
	Google *googleapi.Client
}

// Credentials membaca kredensial OAuth dan mendekripsi Client Secret
// untuk pemakaian server. store.ErrNotFound bila belum diisi;
// secretbox.ErrDecrypt bila AWANPLOD_SECRET sudah berganti.
func (r *Refresher) Credentials(ctx context.Context) (clientID, clientSecret string, err error) {
	creds, err := r.Store.GoogleCredentials(ctx)
	if err != nil {
		return "", "", err
	}
	secret, err := r.Box.Decrypt(secretbox.ContextGoogleClientSecret, creds.ClientSecretEnc)
	if err != nil {
		return "", "", err
	}
	return creds.ClientID, secret, nil
}

// AccessTokenFor menukar refresh token terenkripsi menjadi access
// token segar.
//
// Scope respons refresh divalidasi terhadap requiredScopes: bila field
// scope ada dan menyusut dari yang dibutuhkan (izin dicabut sebagian),
// error insufficient_scope dikembalikan dan pemanggil menandai tautan
// perlu tautkan ulang. Scope absen berarti sama dengan yang diminta
// (RFC 6749) dan diterima.
//
// Bila Google merotasi refresh token (mengembalikan refresh_token baru),
// token baru disimpan terenkripsi ke semua baris yang memakai token lama
// yang sama sebelum access token dipakai, karena token lama bisa saja
// langsung tidak berlaku.
func (r *Refresher) AccessTokenFor(ctx context.Context, contextName, refreshTokenEnc string, requiredScopes []string) (string, error) {
	clientID, clientSecret, err := r.Credentials(ctx)
	if err != nil {
		return "", err
	}
	refreshToken, err := r.Box.Decrypt(contextName, refreshTokenEnc)
	if err != nil {
		return "", err
	}
	tokens, err := r.Google.RefreshAccessToken(ctx, clientID, clientSecret, refreshToken)
	if err != nil {
		return "", err
	}
	if tokens.RefreshToken != "" && tokens.RefreshToken != refreshToken {
		if err := r.persistRotatedRefreshToken(ctx, refreshToken, tokens.RefreshToken); err != nil {
			return "", err
		}
	}
	if err := tokens.CheckScopes(requiredScopes); err != nil {
		return "", err
	}
	return tokens.AccessToken, nil
}

// persistRotatedRefreshToken menyimpan refresh token hasil rotasi
// (terenkripsi) ke semua channel yang masih memakai token lama yang
// sama — akun brand multi-channel berbagi satu token.
func (r *Refresher) persistRotatedRefreshToken(ctx context.Context, oldToken, newToken string) error {
	channels, err := r.Store.ListChannels(ctx)
	if err != nil {
		return err
	}
	for _, ch := range channels {
		plain, err := r.Box.Decrypt(secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc)
		if err != nil || plain != oldToken {
			continue // baris tak terbaca sudah berstatus perlu tautkan ulang sendiri
		}
		enc, err := r.Box.Encrypt(secretbox.ContextChannelRefreshToken, newToken)
		if err != nil {
			return err
		}
		if err := r.Store.UpdateChannelRefreshToken(ctx, ch.ID, enc); err != nil {
			return err
		}
	}
	return nil
}

// DriveAPIKey membaca API key Google Drive terenkripsi untuk unduhan
// link berbagi. Belum diisi menghasilkan ("", nil): pemanggil memakai
// fallback usercontent. Ciphertext tak terbaca (AWANPLOD_SECRET
// berganti) juga menghasilkan ("", nil) agar unduhan tetap jalan lewat
// fallback; admin mengisi ulang API key di Pengaturan.
func (r *Refresher) DriveAPIKey(ctx context.Context) (string, error) {
	enc, err := r.Store.DriveAPIKeyEnc(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	key, err := r.Box.Decrypt(secretbox.ContextDriveAPIKey, enc)
	if err != nil {
		return "", nil
	}
	return key, nil
}

// StatusFromError memetakan kegagalan validasi/refresh ke status
// tautan tersimpan: invalid_grant (izin mati), insufficient_scope
// (izin menyusut), token tak terbaca, dan kredensial belum diisi =
// perlu tautkan ulang; sisanya bermasalah.
func StatusFromError(err error) (status, message string) {
	if errors.Is(err, secretbox.ErrDecrypt) {
		return store.StatusNeedsRelink,
			"Token tersimpan tidak bisa dibuka (AWANPLOD_SECRET mungkin berganti). Tautkan ulang akun ini."
	}
	if errors.Is(err, store.ErrNotFound) {
		return store.StatusNeedsRelink,
			"Kredensial OAuth Google belum diisi. Isi di Pengaturan lalu tautkan ulang."
	}
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		if apiErr.Code == "invalid_grant" || apiErr.Code == "insufficient_scope" {
			return store.StatusNeedsRelink, apiErr.Message
		}
		return store.StatusProblem, apiErr.Message
	}
	return store.StatusProblem, "Pemeriksaan koneksi gagal. Coba cek ulang."
}
