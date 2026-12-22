package auth

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHashDanVerifyPassword(t *testing.T) {
	hash, err := HashPassword("kata-sandi-rahasia")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Errorf("format hash tidak dikenal: %s", hash)
	}
	if strings.Contains(hash, "kata-sandi-rahasia") {
		t.Error("hash mengandung kata sandi mentah")
	}
	if !VerifyPassword(hash, "kata-sandi-rahasia") {
		t.Error("kata sandi benar harus lolos")
	}
	if VerifyPassword(hash, "kata-sandi-salah") {
		t.Error("kata sandi salah tidak boleh lolos")
	}
	// Dua hash kata sandi sama harus beda (salt acak).
	hash2, err := HashPassword("kata-sandi-rahasia")
	if err != nil {
		t.Fatal(err)
	}
	if hash == hash2 {
		t.Error("hash harus memakai salt acak")
	}
}

func TestVerifyPasswordHashRusak(t *testing.T) {
	for _, bad := range []string{
		"",
		"bukan-hash",
		"$argon2id$v=19$m=65536,t=3,p=2$!!!$!!!",
		"$argon2id$v=19$m=999999999,t=3,p=2$c2FsdA$aGFzaA", // memori tidak masuk akal
		"$bcrypt$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
	} {
		if VerifyPassword(bad, "apa pun") {
			t.Errorf("hash rusak %q tidak boleh lolos", bad)
		}
	}
}

func TestCSRFToken(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	cookie, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	field := CSRFToken(secret, cookie)
	if !ValidCSRF(secret, cookie, field) {
		t.Error("token CSRF sah harus lolos")
	}
	if ValidCSRF(secret, cookie, field+"x") {
		t.Error("token CSRF diubah tidak boleh lolos")
	}
	if ValidCSRF(secret, "cookie-lain", field) {
		t.Error("token CSRF untuk cookie lain tidak boleh lolos")
	}
	if ValidCSRF([]byte("secret-lain-0123456789abcdef0123"), cookie, field) {
		t.Error("token CSRF dengan secret lain tidak boleh lolos")
	}
	if ValidCSRF(secret, "", field) || ValidCSRF(secret, cookie, "") {
		t.Error("token kosong tidak boleh lolos")
	}
}

func TestHashToken(t *testing.T) {
	token, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if HashToken(token) == token {
		t.Error("hash token tidak boleh sama dengan token mentah")
	}
	if HashToken(token) != HashToken(token) {
		t.Error("hash token harus deterministik")
	}
}

func TestLoginLimiter(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	l := NewLoginLimiter(3, 15*time.Minute)
	l.now = func() time.Time { return now }

	key := "1.2.3.4|admin"
	for i := 0; i < 3; i++ {
		if !l.Reserve(key) {
			t.Fatalf("percobaan %d harus boleh", i+1)
		}
		l.ReleaseFailure(key)
	}
	if l.Reserve(key) {
		t.Error("sesudah 3 kegagalan harus diblokir")
	}
	if !l.Reserve("5.6.7.8|admin") {
		t.Error("kunci lain tidak boleh ikut terblokir")
	}
	l.Release("5.6.7.8|admin")

	// Sesudah jendela lewat, boleh lagi.
	now = now.Add(16 * time.Minute)
	if !l.Reserve(key) {
		t.Error("sesudah jendela waktu lewat harus boleh lagi")
	}
	l.ReleaseFailure(key)

	// Sukses menghapus catatan kegagalan.
	l.Reserve(key)
	l.ReleaseFailure(key) // 2 kegagalan tercatat
	l.Reserve(key)
	l.ReleaseSuccess(key)
	for i := 0; i < 2; i++ {
		if !l.Reserve(key) {
			t.Fatalf("percobaan %d sesudah sukses harus boleh", i+1)
		}
		l.ReleaseFailure(key)
	}
	if !l.Reserve(key) {
		t.Error("2 kegagalan sesudah sukses belum boleh memblokir (batas 3)")
	}
	l.Release(key) // pelepasan netral tidak mencatat kegagalan
	if !l.Reserve(key) {
		t.Error("pelepasan netral tidak boleh mengunci")
	}
	l.ReleaseFailure(key)
	if l.Reserve(key) {
		t.Error("kegagalan ke-3 sesudah sukses harus memblokir")
	}
}

// Regresi: percobaan paralel harus ikut dihitung sebelum verifikasi, jadi
// hanya sejumlah batas yang lolos reservasi, sisanya ditolak.
func TestLoginLimiterReservasiParalel(t *testing.T) {
	l := NewLoginLimiter(5, 15*time.Minute)
	key := "1.2.3.4|admin"

	const n = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make(chan bool, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- l.Reserve(key)
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	allowed := 0
	for ok := range results {
		if ok {
			allowed++
		}
	}
	if allowed != 5 {
		t.Errorf("reservasi paralel yang lolos = %d, mau tepat 5", allowed)
	}

	// Satu sukses melepas slot + menghapus kegagalan: user sah tidak
	// terkunci selamanya oleh percobaan yang sedang berjalan.
	l.ReleaseSuccess(key)
	if !l.Reserve(key) {
		t.Error("sesudah satu sukses harus ada slot lagi")
	}
	l.Release(key)
	// Empat kegagalan sisanya tidak langsung mengunci penuh karena
	// kegagalan lama sudah dihapus sukses tadi.
	for i := 0; i < 4; i++ {
		l.ReleaseFailure(key)
	}
	if !l.Reserve(key) {
		t.Error("4 kegagalan sesudah sukses belum boleh memblokir (batas 5)")
	}
	l.ReleaseFailure(key)
	if l.Reserve(key) {
		t.Error("kegagalan ke-5 sesudah sukses harus memblokir")
	}
}

// Regresi: map limiter tidak tumbuh tanpa batas — entri kedaluwarsa disapu,
// jumlah entri dibatasi cap, dan kunci raksasa disimpan sebagai hash.
func TestLoginLimiterPertumbuhanTerbatas(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	l := NewLoginLimiter(5, 15*time.Minute)
	l.now = func() time.Time { return now }

	// Kunci raksasa tidak disimpan apa adanya.
	huge := "1.2.3.4|" + strings.Repeat("a", 64<<10)
	if !l.Reserve(huge) {
		t.Fatal("reservasi kunci raksasa harus boleh")
	}
	l.ReleaseFailure(huge)
	for key := range l.attempts {
		if len(key) > maxLimiterKeyLen {
			t.Errorf("kunci tersimpan %d byte, mau <= %d", len(key), maxLimiterKeyLen)
		}
	}

	// Sapuan: entri kedaluwarsa hilang saat Reserve berikutnya sesudah
	// interval sapuan.
	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("10.0.0.%d|admin", i)
		l.Reserve(key)
		l.ReleaseFailure(key)
	}
	if len(l.attempts) != 101 {
		t.Fatalf("entri sebelum kedaluwarsa = %d, mau 101", len(l.attempts))
	}
	now = now.Add(16 * time.Minute)
	l.Reserve("192.0.2.1|admin")
	l.Release("192.0.2.1|admin")
	if len(l.attempts) != 0 {
		t.Errorf("entri sesudah sapuan = %d, mau 0", len(l.attempts))
	}

	// Cap: banjir kunci berbeda tidak membuat map melewati batas, dan
	// lockout yang sudah penuh tidak ikut tereviksi oleh banjir itu.
	locked := "192.0.2.99|admin"
	for i := 0; i < 5; i++ {
		l.Reserve(locked)
		l.ReleaseFailure(locked)
	}
	for i := 0; i < maxLimiterEntries+500; i++ {
		key := fmt.Sprintf("203.0.113.%d|user%d", i%256, i)
		if l.Reserve(key) {
			l.ReleaseFailure(key)
		}
	}
	if len(l.attempts) > maxLimiterEntries {
		t.Errorf("entri sesudah banjir = %d, mau <= %d", len(l.attempts), maxLimiterEntries)
	}
	if l.Reserve(locked) {
		t.Error("lockout penuh tidak boleh hilang tereviksi banjir kunci")
	}
}
