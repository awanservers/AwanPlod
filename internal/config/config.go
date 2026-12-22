// Package config membaca konfigurasi AwanPlod dari environment variable.
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// testSecret hanya dipakai bila AWANPLOD_ENV=test dan AWANPLOD_SECRET kosong.
// Nilai ini bukan rahasia dan tidak boleh dipakai di luar pengujian.
const testSecret = "awanplod-test-secret-hanya-untuk-pengujian-0123456789"

// placeholderSecrets adalah nilai contoh yang pernah tampil di
// .env.example/README. Nilai-nilai ini diketahui publik, jadi menolaknya
// mencegah instalasi jalan dengan secret yang bisa ditebak siapa pun
// hanya karena operator lupa mengganti contohnya.
var placeholderSecrets = map[string]bool{
	"ganti-dengan-hasil-openssl-rand-hex-32":        true,
	"ganti-dengan-rahasia-acak-minimal-32-karakter": true,
	"ganti-dengan-secret-acak-minimal-32-karakter":  true,
	"changeme-changeme-changeme-changeme":           true,
	testSecret:                                      true,
}

// Config adalah konfigurasi runtime AwanPlod.
type Config struct {
	// Secret adalah kunci enkripsi + penandatanganan sesi/CSRF.
	Secret []byte
	// Port adalah port HTTP yang didengarkan.
	Port int
	// DataDir adalah direktori penyimpanan data (SQLite).
	DataDir string
	// Env adalah nilai AWANPLOD_ENV (mis. "test"); kosong berarti produksi.
	Env string
	// TrustProxy: percaya header X-Forwarded-For/X-Forwarded-Proto dari
	// reverse proxy (entri terakhir yang valid = yang ditulis satu hop
	// proxy terdekat, benar untuk proxy overwrite maupun append).
	// Default false. Hanya aktifkan bila aplikasi HANYA bisa diakses lewat
	// reverse proxy tepercaya yang memasang header itu; bila aplikasi bisa
	// diakses langsung, klien bisa memalsukan header untuk melewati rate
	// limit login dan memalsukan skema HTTPS.
	TrustProxy bool
	// PublicOrigin memin origin publik aplikasi (mis.
	// "https://awanplod.awanservers.com") untuk Redirect URI OAuth.
	// Kosong berarti origin diturunkan dari Host request. Di produksi
	// isi ini agar Host asing di belakang reverse proxy tidak bisa
	// menggeser Redirect URI yang ditampilkan/dipakai panel.
	PublicOrigin string
}

// Load membaca konfigurasi dari environment.
//
//   - AWANPLOD_SECRET: wajib, minimal 32 karakter. Boleh kosong hanya bila
//     AWANPLOD_ENV=test (dipakai secret pengujian eksplisit).
//   - PORT: default 8080.
//   - DATA_DIR: default ./data.
//   - TRUST_PROXY: default false; "true"/"1" mempercayai X-Forwarded-For
//     dan X-Forwarded-Proto. Hanya aktifkan di belakang reverse proxy
//     tepercaya yang menjadi satu-satunya jalan masuk ke aplikasi.
//   - AWANPLOD_PUBLIC_ORIGIN: opsional; origin publik persis
//     "skema://host[:port]" tanpa path/query/fragment, mis.
//     "https://awanplod.awanservers.com". Memin Redirect URI OAuth ke
//     origin ini, tidak mengikuti Host request.
func Load() (Config, error) {
	return loadFrom(os.Getenv)
}

func loadFrom(getenv func(string) string) (Config, error) {
	cfg := Config{
		Port:    8080,
		DataDir: "./data",
		Env:     strings.TrimSpace(getenv("AWANPLOD_ENV")),
	}

	secret := getenv("AWANPLOD_SECRET")
	if secret != "" && placeholderSecrets[strings.ToLower(strings.TrimSpace(secret))] {
		return Config{}, fmt.Errorf("AWANPLOD_SECRET masih nilai contoh/placeholder; buat secret acak sungguhan (openssl rand -hex 32)")
	}
	if secret == "" {
		if cfg.Env != "test" {
			return Config{}, fmt.Errorf("AWANPLOD_SECRET wajib diisi (minimal 32 karakter)")
		}
		secret = testSecret
	}
	if len(secret) < 32 {
		return Config{}, fmt.Errorf("AWANPLOD_SECRET terlalu pendek: minimal 32 karakter")
	}
	cfg.Secret = []byte(secret)

	if raw := strings.TrimSpace(getenv("PORT")); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return Config{}, fmt.Errorf("PORT tidak valid: %q", raw)
		}
		cfg.Port = port
	}

	if dir := strings.TrimSpace(getenv("DATA_DIR")); dir != "" {
		cfg.DataDir = dir
	}

	if raw := strings.TrimSpace(getenv("TRUST_PROXY")); raw != "" {
		trust, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("TRUST_PROXY tidak valid: %q (isi true atau false)", raw)
		}
		cfg.TrustProxy = trust
	}

	if raw := strings.TrimSpace(getenv("AWANPLOD_PUBLIC_ORIGIN")); raw != "" {
		origin, err := parsePublicOrigin(raw)
		if err != nil {
			return Config{}, err
		}
		cfg.PublicOrigin = origin
	}

	return cfg, nil
}

// parsePublicOrigin memvalidasi dan menormalkan AWANPLOD_PUBLIC_ORIGIN:
// hanya "http://host[:port]" atau "https://host[:port]" (garis miring
// tunggal di akhir ditoleransi lalu dibuang). Path, query, fragment, dan
// userinfo ditolak karena Redirect URI dibangun dengan menempelkan
// "/oauth/callback" ke origin ini — sisa apa pun akan menghasilkan URI
// yang tidak cocok dengan yang didaftarkan ke Google.
func parsePublicOrigin(raw string) (string, error) {
	invalid := func() (string, error) {
		return "", fmt.Errorf("AWANPLOD_PUBLIC_ORIGIN tidak valid: %q (isi persis skema://host, mis. https://awanplod.awanservers.com)", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return invalid()
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return invalid()
	}
	if u.User != nil || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return invalid()
	}
	if u.Path != "" && u.Path != "/" {
		return invalid()
	}
	host := u.Hostname()
	if host == "" {
		return invalid()
	}
	// Hostname hanya huruf/angka/titik/strip (atau IPv6/IPv4, yang
	// karakternya tercakup di bawah); garis bawah dan karakter lain
	// bukan nama host yang sah untuk Redirect URI Google.
	for _, c := range host {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '-', c == ':':
		default:
			return invalid()
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return invalid()
		}
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}
