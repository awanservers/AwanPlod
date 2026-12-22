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
