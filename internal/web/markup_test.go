package web_test

import (
	"net/http"
	"strings"
	"testing"
)

// Regresi QA visual 2026-12-22: sidebar terlihat aktif dobel karena
// hover = latar active dan JS tidak menjamin satu aktif. Markup
// data-nav unik, JS memilih prefix terpanjang saja, CSS hover
// berbeda dari active. Sekalian: judul tidak triplikasi (tanpa
// topbar/footer legal di panel), Reset Kata Sandi kosong berisi
// penjelasan + CTA, tombol salin Redirect URI ada.
func TestMarkupSidebarAktifTunggalDanPanelRingkas(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)

	_, body := admin.do(http.MethodGet, "/log", nil)
	for _, nav := range []string{`data-nav="/"`, `data-nav="/tugas"`, `data-nav="/channel"`,
		`data-nav="/log"`, `data-nav="/pengguna"`, `data-nav="/pengaturan"`} {
		if n := strings.Count(body, nav); n != 1 {
			t.Errorf("%s muncul %d kali, mau tepat 1", nav, n)
		}
	}
	if strings.Contains(body, "content-topbar") || strings.Contains(body, "content-title") {
		t.Error("topbar judul dobel masih ada di panel")
	}
	if strings.Contains(body, `class="footer"`) {
		t.Error("footer legal masih tampil di halaman panel")
	}

	_, js := admin.do(http.MethodGet, "/static/app.js", nil)
	if !strings.Contains(js, "prefix.length > best") {
		t.Error("JS menu aktif tidak memilih prefix terpanjang (bisa dobel)")
	}
	_, css := admin.do(http.MethodGet, "/static/style.css", nil)
	if strings.Contains(css, ".side-nav a:hover { background: var(--surface-2)") {
		t.Error("hover sidebar masih sama dengan latar active")
	}
	if !strings.Contains(css, ".btn:disabled") {
		t.Error("gaya tombol disabled hilang")
	}

	// Admin satu-satunya akun: tab Reset tidak boleh kosong melompong.
	_, body = admin.do(http.MethodGet, "/pengguna", nil)
	if !strings.Contains(body, "Belum ada akun lain") ||
		!strings.Contains(body, "Ganti Kata Sandi Saya") {
		t.Error("empty state Reset Kata Sandi tidak berisi penjelasan + CTA")
	}

	_, body = admin.do(http.MethodGet, "/pengaturan", nil)
	if !strings.Contains(body, `data-copy-target="redirect-uri"`) {
		t.Error("tombol salin Redirect URI tidak ada")
	}
	if strings.Contains(body, "—") {
		t.Error("em dash masih ada di teks Pengaturan")
	}
}

// Wizard Tugas Baru: Lanjut/Kembali per tab, submit hanya di panel
// akhir, counter batas YouTube, JS guard lompat tab + validasi panel.
func TestMarkupWizardTugasBaruDanCounter(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)

	_, body := admin.do(http.MethodGet, "/tugas/baru", nil)
	for _, want := range []string{
		`data-tabs data-wizard`,
		`data-counter="title" data-counter-max="100"`,
		`data-counter="description" data-counter-max="5000"`,
		`0/5000 byte`,
		`data-counter="tags" data-counter-max="500"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("form tugas tidak memuat %q", want)
		}
	}
	if n := strings.Count(body, "data-wizard-next"); n != 2 {
		t.Errorf("tombol Lanjut = %d, mau 2", n)
	}
	if n := strings.Count(body, "data-wizard-back"); n != 2 {
		t.Errorf("tombol Kembali = %d, mau 2", n)
	}
	// Submit tepat satu dan berada sesudah panel jadwal dibuka,
	// bukan di panel file/metadata.
	if n := strings.Count(body, "Buat Tugas Terjadwal"); n != 1 {
		t.Errorf("tombol submit = %d, mau 1", n)
	}
	jadwal := strings.Index(body, `id="panel-jadwal"`)
	submit := strings.Index(body, "Buat Tugas Terjadwal")
	if jadwal < 0 || submit < jadwal {
		t.Error("submit tidak berada di panel akhir Deklarasi & Jadwal")
	}
	// Tanpa JS wizard-nav disembunyikan CSS, submit tetap tampil.
	_, css := admin.do(http.MethodGet, "/static/style.css", nil)
	if !strings.Contains(css, ".wizard-nav { display: none; }") ||
		!strings.Contains(css, ".tabs-ready .wizard-nav") {
		t.Error("CSS wizard-nav fallback tanpa JS hilang")
	}
	_, js := admin.do(http.MethodGet, "/static/app.js", nil)
	for _, want := range []string{
		"firstInvalidBefore", "panelErrors", "data-wizard-next",
		"tagTotal", "TextEncoder", "Submit hanya dari tab akhir",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("JS wizard tidak memuat %q", want)
		}
	}
}

func TestMarkupJamPanelZonaBrowser(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	_, body := admin.do(http.MethodGet, "/", nil)
	if !strings.Contains(body, "data-clock") {
		t.Error("panel harus punya jam kanan atas (data-clock)")
	}
	_, js := admin.do(http.MethodGet, "/static/app.js", nil)
	for _, want := range []string{"resolvedOptions().timeZone", "Asia/Jakarta",
		"Asia/Makassar", "Asia/Jayapura", "data-publish-at", "data-browser-tz",
		"data-schedule-edit", "setInterval(tick, 1000)",
		// Zona ber-offset +7 (mis. Asia/Bangkok) berlabel WIB, bukan GMT+7.
		"tzOffsetMinutes", "offset === 420", "offset === 480", "offset === 540",
		"data-log-at"} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js tidak memuat %q", want)
		}
	}
}
