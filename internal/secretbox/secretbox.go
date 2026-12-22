// Package secretbox mengenkripsi nilai rahasia (Client Secret Google,
// refresh token channel, API key Drive) sebelum disimpan di SQLite.
//
// Kunci AES-256 diturunkan dari AWANPLOD_SECRET dengan HKDF-SHA256 per
// konteks pemakaian, jadi ciphertext satu konteks tidak bisa dibuka
// sebagai konteks lain. Format tersimpan berversi:
//
//	v1.<base64url(nonce acak 12 byte || ciphertext AES-256-GCM)>
//
// Nonce acak baru untuk setiap nilai: mengenkripsi plaintext yang sama
// dua kali menghasilkan ciphertext berbeda. Nilai terenkripsi tidak
// pernah ditampilkan balik ke halaman maupun ditulis ke log.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Konteks enkripsi. Nilai konteks ikut menentukan kunci turunan dan AAD,
// jadi jangan diubah sesudah data tersimpan (ciphertext lama tidak akan
// bisa dibuka lagi).
const (
	ContextGoogleClientSecret  = "google-client-secret"
	ContextChannelRefreshToken = "channel-refresh-token"
	// ContextDriveAPIKey: API key Google Drive untuk unduhan link
	// berbagi; terenkripsi, tidak tampil balik, tidak masuk log.
	ContextDriveAPIKey = "drive-api-key"
	// ContextUploadSessionURI: URI sesi resumable YouTube adalah
	// kredensial kemampuan untuk melanjutkan upload; perlakukan
	// seperti token (terenkripsi, tidak tampil, tidak masuk log).
	ContextUploadSessionURI = "upload-session-uri"
)

const formatPrefix = "v1."

// ErrDecrypt dikembalikan bila ciphertext rusak, diubah (tamper), konteks
// salah, atau AWANPLOD_SECRET sudah berganti sejak nilai disimpan.
var ErrDecrypt = errors.New("nilai terenkripsi tidak bisa dibuka")

// Box mengenkripsi dan mendekripsi nilai rahasia dengan kunci turunan
// secret aplikasi.
type Box struct {
	secret []byte
}

// New membuat Box dari AWANPLOD_SECRET.
func New(secret []byte) *Box {
	return &Box{secret: secret}
}

// keyFor menurunkan kunci AES-256 untuk satu konteks.
func (b *Box) keyFor(context string) ([]byte, error) {
	return hkdf.Key(sha256.New, b.secret, nil, "awanplod/v1/"+context, 32)
}

func (b *Box) aeadFor(context string) (cipher.AEAD, error) {
	key, err := b.keyFor(context)
	if err != nil {
		return nil, fmt.Errorf("menurunkan kunci enkripsi: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("membuat cipher: %w", err)
	}
	return cipher.NewGCM(block)
}

// Encrypt mengenkripsi plaintext untuk konteks tertentu.
func (b *Box) Encrypt(context, plaintext string) (string, error) {
	aead, err := b.aeadFor(context)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("membuat nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), []byte(context))
	return formatPrefix + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Decrypt membuka ciphertext hasil Encrypt untuk konteks yang sama.
func (b *Box) Decrypt(context, encoded string) (string, error) {
	raw, ok := strings.CutPrefix(encoded, formatPrefix)
	if !ok {
		return "", ErrDecrypt
	}
	sealed, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", ErrDecrypt
	}
	aead, err := b.aeadFor(context)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize() {
		return "", ErrDecrypt
	}
	nonce, ciphertext := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte(context))
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plaintext), nil
}
