package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/awanservers/AwanPlod/internal/store"
)

// TestKelolaAkunDiMenuPengguna: menu Pengguna admin (RBAC) membuat,
// mereset, menghapus akun; Pengaturan hanya kredensial + sandi sendiri.
func TestKelolaAkunDiMenuPengguna(t *testing.T) {
	st, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)

	resp, body := admin.do(http.MethodGet, "/pengguna", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /pengguna = %d, mau 200", resp.StatusCode)
	}
	for _, want := range []string{"Daftar Akun", "Buat Akun", "Reset Kata Sandi", adminUser, "Belum terikat channel"} {
		if !strings.Contains(body, want) {
			t.Errorf("menu pengguna tidak memuat %q", want)
		}
	}
	_, settingsBody := admin.do(http.MethodGet, "/pengaturan", nil)
	if !strings.Contains(settingsBody, "Kata Sandi Saya") ||
		strings.Contains(settingsBody, "Daftar Akun") {
		t.Error("pengaturan harus hanya kredensial + sandi sendiri, bukan kelola akun")
	}
	csrf := csrfFrom(t, body)

	// Validasi: nama jelek, sandi pendek, konfirmasi beda.
	for name, form := range map[string]url.Values{
		"nama jelek":      {"username": {"a!"}, "password": {"sandi-operator-1"}, "password_confirm": {"sandi-operator-1"}},
		"sandi pendek":    {"username": {"operator1"}, "password": {"pendek"}, "password_confirm": {"pendek"}},
		"konfirmasi beda": {"username": {"operator1"}, "password": {"sandi-operator-1"}, "password_confirm": {"sandi-operator-2"}},
	} {
		form.Set("csrf_token", csrf)
		resp, _ := admin.do(http.MethodPost, "/pengguna", form)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("buat operator %s = %d, mau 400", name, resp.StatusCode)
		}
	}

	// Buat operator sah.
	resp, _ = admin.do(http.MethodPost, "/pengguna", url.Values{
		"csrf_token": {csrf}, "username": {"operator1"},
		"password": {"sandi-operator-1"}, "password_confirm": {"sandi-operator-1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST buat operator = %d, mau 303", resp.StatusCode)
	}
	// Nama sama beda huruf besar/kecil ditolak jelas.
	resp, body = admin.do(http.MethodPost, "/pengguna", url.Values{
		"csrf_token": {csrf}, "username": {"OPERATOR1"},
		"password": {"sandi-operator-1"}, "password_confirm": {"sandi-operator-1"},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "sudah dipakai") {
		t.Errorf("operator dobel = %d, mau 400 sudah dipakai", resp.StatusCode)
	}
	// Nama admin juga tidak bisa dipakai ulang.
	resp, _ = admin.do(http.MethodPost, "/pengguna", url.Values{
		"csrf_token": {csrf}, "username": {adminUser},
		"password": {"sandi-operator-1"}, "password_confirm": {"sandi-operator-1"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("operator bernama admin = %d, mau 400", resp.StatusCode)
	}

	opUser, err := st.UserByUsername(context.Background(), "operator1")
	if err != nil || opUser.Role != store.RoleOperator {
		t.Fatalf("operator tersimpan = %+v, %v", opUser, err)
	}

	// Operator bisa masuk, tetapi tetap 403 di Pengaturan dan tidak
	// bisa membuat operator lain.
	op := newClient(t, handler)
	if resp := login(t, op, "operator1", "sandi-operator-1"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login operator = %d, mau 303", resp.StatusCode)
	}
	resp, _ = op.do(http.MethodGet, "/pengaturan", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("operator GET /pengaturan = %d, mau 403", resp.StatusCode)
	}

	// Reset kata sandi operator: sesi lama operator dicabut, sandi
	// lama mati, sandi baru jalan.
	resp, body = admin.do(http.MethodGet, "/pengguna", nil)
	csrf = csrfFrom(t, body)
	resp, _ = admin.do(http.MethodPost,
		fmt.Sprintf("/pengguna/%d/sandi", opUser.ID), url.Values{
			"csrf_token": {csrf}, "password": {"sandi-operator-baru"},
			"password_confirm": {"sandi-operator-baru"},
		})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset sandi operator = %d, mau 303", resp.StatusCode)
	}
	resp, _ = op.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("sesi operator sesudah reset = %d ke %q, mau 303 ke /login",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	op2 := newClient(t, handler)
	if resp := login(t, op2, "operator1", "sandi-operator-1"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login sandi lama operator = %d, mau 401", resp.StatusCode)
	}
	if resp := login(t, op2, "operator1", "sandi-operator-baru"); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("login sandi baru operator = %d, mau 303", resp.StatusCode)
	}

	// Hapus admin dilarang; reset sandi sendiri lewat menu Pengguna
	// ditolak (jalurnya Pengaturan).
	adminUserRow, err := st.UserByUsername(context.Background(), adminUser)
	if err != nil {
		t.Fatal(err)
	}
	resp, _ = admin.do(http.MethodPost,
		fmt.Sprintf("/pengguna/%d/hapus", adminUserRow.ID),
		url.Values{"csrf_token": {csrf}})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("hapus admin lewat jalur operator = %d, mau 404", resp.StatusCode)
	}
	resp, _ = admin.do(http.MethodPost,
		fmt.Sprintf("/pengguna/%d/sandi", adminUserRow.ID), url.Values{
			"csrf_token": {csrf}, "password": {"sandi-bajakan-123"},
			"password_confirm": {"sandi-bajakan-123"},
		})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("reset sandi sendiri lewat menu pengguna = %d, mau 400", resp.StatusCode)
	}

	// Hapus operator: tidak bisa masuk lagi.
	resp, _ = admin.do(http.MethodPost,
		fmt.Sprintf("/pengguna/%d/hapus", opUser.ID),
		url.Values{"csrf_token": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("hapus operator = %d, mau 303", resp.StatusCode)
	}
	op3 := newClient(t, handler)
	if resp := login(t, op3, "operator1", "sandi-operator-baru"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login operator terhapus = %d, mau 401", resp.StatusCode)
	}
	if _, err := st.UserByUsername(context.Background(), "operator1"); err == nil {
		t.Error("operator masih ada di database sesudah dihapus")
	}
}

// TestGantiKataSandiSendiri: admin mengganti sandinya dari Pengaturan;
// sesi lain dicabut, sesi ini tetap masuk, sandi lama mati.
func TestGantiKataSandiSendiri(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	lain := newClient(t, handler)
	if resp := login(t, lain, adminUser, adminPassword); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login sesi lain = %d, mau 303", resp.StatusCode)
	}

	_, body := admin.do(http.MethodGet, "/pengaturan", nil)
	csrf := csrfFrom(t, body)
	// Sandi saat ini salah ditolak.
	resp, body := admin.do(http.MethodPost, "/pengaturan/sandi", url.Values{
		"csrf_token": {csrf}, "current_password": {"salah-sandi-123"},
		"password": {"sandi-admin-baru"}, "password_confirm": {"sandi-admin-baru"},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "saat ini salah") {
		t.Errorf("ganti sandi, sandi kini salah = %d, mau 400", resp.StatusCode)
	}
	// Sandi baru sama dengan lama ditolak.
	resp, _ = admin.do(http.MethodPost, "/pengaturan/sandi", url.Values{
		"csrf_token": {csrf}, "current_password": {adminPassword},
		"password": {adminPassword}, "password_confirm": {adminPassword},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("ganti sandi sama = %d, mau 400", resp.StatusCode)
	}
	// Ganti sah.
	resp, _ = admin.do(http.MethodPost, "/pengaturan/sandi", url.Values{
		"csrf_token": {csrf}, "current_password": {adminPassword},
		"password": {"sandi-admin-baru"}, "password_confirm": {"sandi-admin-baru"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ganti sandi = %d, mau 303", resp.StatusCode)
	}
	// Sesi ini tetap masuk.
	resp, _ = admin.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("sesi sendiri sesudah ganti sandi = %d, mau 200", resp.StatusCode)
	}
	// Sesi lain dicabut.
	resp, _ = lain.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("sesi lain sesudah ganti sandi = %d ke %q, mau 303 ke /login",
			resp.StatusCode, resp.Header.Get("Location"))
	}
	// Sandi lama mati, baru jalan.
	cek := newClient(t, handler)
	if resp := login(t, cek, adminUser, adminPassword); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login sandi lama admin = %d, mau 401", resp.StatusCode)
	}
	if resp := login(t, cek, adminUser, "sandi-admin-baru"); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("login sandi baru admin = %d, mau 303", resp.StatusCode)
	}
}

// TestHalamanTidakDitemukanRapi adalah regresi QA Task 5: rute tak
// dikenal dan detail tugas tak ada menjawab "404 page not found"
// polos berbahasa Inggris.
func TestHalamanTidakDitemukanRapi(t *testing.T) {
	_, handler := newTestServer(t)
	anon := newClient(t, handler)
	resp, body := anon.do(http.MethodGet, "/halaman-ngawur", nil)
	if resp.StatusCode != http.StatusNotFound ||
		!strings.Contains(body, "Halaman Tidak Ditemukan") ||
		strings.Contains(body, "404 page not found") {
		t.Errorf("GET /halaman-ngawur = %d body %q", resp.StatusCode, body[:min(len(body), 120)])
	}

	admin := newClient(t, handler)
	setupAdmin(t, admin)
	resp, body = admin.do(http.MethodGet, "/tugas/9999", nil)
	if resp.StatusCode != http.StatusNotFound ||
		!strings.Contains(body, "Halaman Tidak Ditemukan") {
		t.Errorf("GET /tugas/9999 = %d, mau 404 rapi", resp.StatusCode)
	}
	// Method salah pada rute dikenal tetap 405, bukan tertelan 404.
	resp, _ = admin.do(http.MethodGet, "/logout", nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET /logout = %d, mau 405", resp.StatusCode)
	}
}

// TestBerandaTanpaInlineStyleProgress adalah regresi QA Task 5: lebar
// progress bar ditulis inline style yang diblokir CSP style-src
// 'self', jadi semua bar tampil penuh berapa pun persennya.
func TestBerandaTanpaInlineStyleProgress(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	resp, body := admin.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d, mau 200", resp.StatusCode)
	}
	if strings.Contains(body, `style="width:`) {
		t.Error("beranda masih memakai inline style lebar progress (diblokir CSP)")
	}
	if !strings.Contains(body, `rel="icon"`) {
		t.Error("layout tidak memasang favicon (browser meminta /favicon.ico -> 404)")
	}
	if !strings.Contains(body, `/static/app.js`) {
		t.Error("layout tidak memuat app.js")
	}
}

// Test404SaatLoginNoStoreDanAsetBerversi adalah minor Task 5/6:
// halaman 404 saat login memuat nama pengguna + CSRF di layout, jadi
// wajib no-store; URL aset statis membawa sidik jari isi (?v=...) agar
// CSS/JS lama tidak nyangkut di cache sesudah upgrade.
func Test404SaatLoginNoStoreDanAsetBerversi(t *testing.T) {
	_, handler := newTestServer(t)
	anon := newClient(t, handler)
	resp, _ := anon.do(http.MethodGet, "/halaman-ngawur", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /halaman-ngawur anon = %d, mau 404", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got == "no-store" {
		t.Error("404 anon tidak perlu no-store (tidak memuat data pengguna)")
	}

	admin := newClient(t, handler)
	setupAdmin(t, admin)
	resp, body := admin.do(http.MethodGet, "/halaman-ngawur", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /halaman-ngawur login = %d, mau 404", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("404 saat login Cache-Control = %q, mau no-store", got)
	}
	for _, want := range []string{"/static/style.css?v=", "/static/app.js?v="} {
		if !strings.Contains(body, want) {
			t.Errorf("layout tidak memuat aset berversi %q", want)
		}
	}
	// Hanya v yang sama dengan sidik jari isi saat ini yang boleh
	// immutable; v tebakan/lama dan tanpa v wajib no-store agar isi
	// sekarang tidak terkunci setahun di cache bawah URL yang salah.
	versi := body[strings.Index(body, "/static/style.css?v=")+len("/static/style.css?v="):]
	versi = versi[:strings.Index(versi, `"`)]
	resp, _ = admin.do(http.MethodGet, "/static/style.css?v="+versi, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/style.css?v=<versi> = %d, mau 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("aset statis berversi benar Cache-Control = %q, mau memuat immutable", got)
	}
	for _, path := range []string{"/static/style.css?v=apa-saja", "/static/style.css", "/static/app.js?v=apa-saja"} {
		resp, _ = admin.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d, mau 200", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s Cache-Control = %q, mau no-store", path, got)
		}
	}
}

// TestKonfirmasiHapusAkunMenyebutRiwayat: menghapus akun tidak
// menghapus riwayat tugas; channel-nya menjadi belum terikat.
func TestKonfirmasiHapusAkunMenyebutRiwayat(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	_, body := admin.do(http.MethodGet, "/pengguna", nil)
	resp, _ := admin.do(http.MethodPost, "/pengguna", url.Values{
		"csrf_token": {csrfFrom(t, body)}, "username": {"operator1"},
		"password": {"sandi-operator-1"}, "password_confirm": {"sandi-operator-1"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST buat akun = %d, mau 303", resp.StatusCode)
	}
	_, body = admin.do(http.MethodGet, "/pengguna", nil)
	if !strings.Contains(body, "Riwayat tugasnya tetap tersimpan") ||
		!strings.Contains(body, "channel-nya menjadi belum terikat") {
		t.Error("konfirmasi hapus akun tidak menyebut riwayat + channel belum terikat")
	}
}

// TestMenuMultiPekerjaanBerTab: Pengguna, Pengaturan, dan Tugas Baru
// memakai tab (tablist/tab/tabpanel berpasangan), bukan semua bagian
// bertumpuk; Beranda/Channel/Log satu alur tetap tanpa tab.
func TestMenuMultiPekerjaanBerTab(t *testing.T) {
	_, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	for path, tabs := range map[string][]string{
		"/pengguna":   {"daftar", "buat", "reset"},
		"/pengaturan": {"oauth", "sandi", "panduan"},
		"/tugas/baru": {"file", "metadata", "jadwal"},
	} {
		_, body := admin.do(http.MethodGet, path, nil)
		if !strings.Contains(body, `role="tablist"`) {
			t.Errorf("%s tanpa tablist", path)
		}
		for _, tab := range tabs {
			for _, want := range []string{
				`id="tab-` + tab + `"`, `aria-controls="panel-` + tab + `"`,
				`id="panel-` + tab + `"`, `aria-labelledby="tab-` + tab + `"`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("%s tidak memuat %s", path, want)
				}
			}
		}
	}
	for _, path := range []string{"/", "/channel", "/log"} {
		_, body := admin.do(http.MethodGet, path, nil)
		if strings.Contains(body, `role="tablist"`) {
			t.Errorf("%s satu alur, tidak boleh ber-tab", path)
		}
	}
}
