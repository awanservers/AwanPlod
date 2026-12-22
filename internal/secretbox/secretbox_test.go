package secretbox_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/awanservers/AwanPlod/internal/secretbox"
)

var testSecret = []byte("secret-pengujian-0123456789abcdef0123")

func TestRoundtripNonceBedaDanTanpaPlaintext(t *testing.T) {
	box := secretbox.New(testSecret)
	const plaintext = "refresh-token-rahasia-123"

	enc1, err := box.Encrypt(secretbox.ContextChannelRefreshToken, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	enc2, err := box.Encrypt(secretbox.ContextChannelRefreshToken, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if enc1 == enc2 {
		t.Error("enkripsi plaintext sama dua kali harus menghasilkan ciphertext berbeda (nonce acak)")
	}
	if !strings.HasPrefix(enc1, "v1.") {
		t.Errorf("ciphertext %q tidak berformat berversi v1.", enc1)
	}
	if strings.Contains(enc1, plaintext) {
		t.Error("ciphertext mengandung plaintext")
	}
	for _, enc := range []string{enc1, enc2} {
		got, err := box.Decrypt(secretbox.ContextChannelRefreshToken, enc)
		if err != nil {
			t.Fatal(err)
		}
		if got != plaintext {
			t.Errorf("roundtrip = %q, mau %q", got, plaintext)
		}
	}
}

func TestTamperKonteksSalahDanSecretBedaDitolak(t *testing.T) {
	box := secretbox.New(testSecret)
	enc, err := box.Encrypt(secretbox.ContextGoogleClientSecret, "GOCSPX-rahasia")
	if err != nil {
		t.Fatal(err)
	}

	// Tamper: ubah satu karakter di tengah ciphertext.
	raw := []byte(enc)
	mid := len(raw) / 2
	if raw[mid] == 'A' {
		raw[mid] = 'B'
	} else {
		raw[mid] = 'A'
	}
	if _, err := box.Decrypt(secretbox.ContextGoogleClientSecret, string(raw)); !errors.Is(err, secretbox.ErrDecrypt) {
		t.Errorf("ciphertext diubah harus ErrDecrypt, dapat %v", err)
	}

	// Konteks lain tidak bisa membuka ciphertext konteks ini.
	if _, err := box.Decrypt(secretbox.ContextChannelRefreshToken, enc); !errors.Is(err, secretbox.ErrDecrypt) {
		t.Errorf("konteks salah harus ErrDecrypt, dapat %v", err)
	}

	// AWANPLOD_SECRET berganti: nilai lama tidak bisa dibuka.
	other := secretbox.New([]byte("secret-lain-0123456789abcdef0123456789"))
	if _, err := other.Decrypt(secretbox.ContextGoogleClientSecret, enc); !errors.Is(err, secretbox.ErrDecrypt) {
		t.Errorf("secret beda harus ErrDecrypt, dapat %v", err)
	}

	// Format rusak / tanpa versi ditolak.
	for _, bad := range []string{"", "plaintext-biasa", "v1.", "v1.!!!", "v2." + enc[3:]} {
		if _, err := box.Decrypt(secretbox.ContextGoogleClientSecret, bad); !errors.Is(err, secretbox.ErrDecrypt) {
			t.Errorf("Decrypt(%q) harus ErrDecrypt, dapat %v", bad, err)
		}
	}
}
