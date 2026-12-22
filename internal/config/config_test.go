package config

import "testing"

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadWajibSecret(t *testing.T) {
	if _, err := loadFrom(envOf(map[string]string{})); err == nil {
		t.Fatal("tanpa AWANPLOD_SECRET harus error")
	}
	if _, err := loadFrom(envOf(map[string]string{"AWANPLOD_SECRET": "pendek"})); err == nil {
		t.Fatal("secret pendek harus error")
	}
}

// Placeholder contoh di .env.example/README lama panjangnya lolos
// syarat 32 karakter; config wajib menolaknya agar instalasi tidak
// jalan dengan secret yang diketahui publik.
func TestLoadTolakSecretPlaceholder(t *testing.T) {
	for _, placeholder := range []string{
		"ganti-dengan-hasil-openssl-rand-hex-32",
		"ganti-dengan-rahasia-acak-minimal-32-karakter",
		testSecret,
	} {
		if _, err := loadFrom(envOf(map[string]string{
			"AWANPLOD_SECRET": placeholder,
		})); err == nil {
			t.Errorf("AWANPLOD_SECRET placeholder %q harus error", placeholder)
		}
	}
}

func TestLoadDefault(t *testing.T) {
	cfg, err := loadFrom(envOf(map[string]string{
		"AWANPLOD_SECRET": "0123456789abcdef0123456789abcdef",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 {
		t.Errorf("port default = %d, mau 8080", cfg.Port)
	}
	if cfg.DataDir != "./data" {
		t.Errorf("data dir default = %q, mau ./data", cfg.DataDir)
	}
	if cfg.TrustProxy {
		t.Error("TRUST_PROXY default harus false")
	}
}

func TestLoadTrustProxy(t *testing.T) {
	secret := map[string]string{"AWANPLOD_SECRET": "0123456789abcdef0123456789abcdef"}
	for raw, want := range map[string]bool{
		"true": true, "1": true, "TRUE": true,
		"false": false, "0": false, "": false,
	} {
		env := map[string]string{"TRUST_PROXY": raw}
		for k, v := range secret {
			env[k] = v
		}
		cfg, err := loadFrom(envOf(env))
		if err != nil {
			t.Fatalf("TRUST_PROXY=%q: %v", raw, err)
		}
		if cfg.TrustProxy != want {
			t.Errorf("TRUST_PROXY=%q = %v, mau %v", raw, cfg.TrustProxy, want)
		}
	}
	for _, bad := range []string{"ya", "yes", "2", "proxy"} {
		env := map[string]string{"TRUST_PROXY": bad}
		for k, v := range secret {
			env[k] = v
		}
		if _, err := loadFrom(envOf(env)); err == nil {
			t.Errorf("TRUST_PROXY=%q harus error", bad)
		}
	}
}

func TestLoadEnvTestBolehTanpaSecret(t *testing.T) {
	cfg, err := loadFrom(envOf(map[string]string{"AWANPLOD_ENV": "test"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Secret) < 32 {
		t.Errorf("secret test terlalu pendek: %d", len(cfg.Secret))
	}
	// Env selain test tetap wajib secret.
	if _, err := loadFrom(envOf(map[string]string{"AWANPLOD_ENV": "dev"})); err == nil {
		t.Fatal("AWANPLOD_ENV=dev tanpa secret harus error")
	}
}

func TestLoadPortDanDataDir(t *testing.T) {
	cfg, err := loadFrom(envOf(map[string]string{
		"AWANPLOD_SECRET": "0123456789abcdef0123456789abcdef",
		"PORT":            "9090",
		"DATA_DIR":        "/tmp/awanplod-data",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 9090 || cfg.DataDir != "/tmp/awanplod-data" {
		t.Errorf("cfg = %+v", cfg)
	}
	for _, bad := range []string{"abc", "0", "70000", "-1"} {
		if _, err := loadFrom(envOf(map[string]string{
			"AWANPLOD_SECRET": "0123456789abcdef0123456789abcdef",
			"PORT":            bad,
		})); err == nil {
			t.Errorf("PORT=%q harus error", bad)
		}
	}
}

func TestLoadPublicOrigin(t *testing.T) {
	secret := "0123456789abcdef0123456789abcdef"
	for raw, want := range map[string]string{
		"":                                   "",
		"https://awanplod.awanservers.com":   "https://awanplod.awanservers.com",
		"https://awanplod.awanservers.com/":  "https://awanplod.awanservers.com",
		"HTTPS://AwanPlod.AwanServers.COM":   "https://awanplod.awanservers.com",
		"http://localhost:8080":              "http://localhost:8080",
		" https://awanplod.awanservers.com ": "https://awanplod.awanservers.com",
	} {
		cfg, err := loadFrom(envOf(map[string]string{
			"AWANPLOD_SECRET": secret, "AWANPLOD_PUBLIC_ORIGIN": raw,
		}))
		if err != nil {
			t.Fatalf("AWANPLOD_PUBLIC_ORIGIN=%q: %v", raw, err)
		}
		if cfg.PublicOrigin != want {
			t.Errorf("AWANPLOD_PUBLIC_ORIGIN=%q = %q, mau %q", raw, cfg.PublicOrigin, want)
		}
	}
	for _, bad := range []string{
		"awanplod.awanservers.com",               // tanpa skema
		"ftp://awanplod.awanservers.com",         // skema bukan http/https
		"https://awanplod.awanservers.com/panel", // path ikut
		"https://awanplod.awanservers.com/?x=1",  // query ikut
		"https://awanplod.awanservers.com/#frag", // fragment ikut
		"https://user@awanplod.awanservers.com",  // userinfo ikut
		"https://",                               // host kosong
		"https://awanplod.awanservers.com:99999", // port di luar jangkauan
		"https://awan_plod.awanservers.com",      // garis bawah bukan host sah
		"https://awanplod .awanservers.com",      // spasi di host
	} {
		if _, err := loadFrom(envOf(map[string]string{
			"AWANPLOD_SECRET": secret, "AWANPLOD_PUBLIC_ORIGIN": bad,
		})); err == nil {
			t.Errorf("AWANPLOD_PUBLIC_ORIGIN=%q harus error", bad)
		}
	}
}
