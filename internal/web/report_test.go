package web_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/web"
)

func seedReport(mock *mockGoogle) {
	mock.mu.Lock()
	defer mock.mu.Unlock()
	mock.reportVideos = []googleapi.VideoInfo{
		{ID: "vidBaru", Title: "Hujan Terbaru", Privacy: "public",
			PublishedAt: taskNow.AddDate(0, 0, -1), ViewCount: 50, LikeCount: 5},
		{ID: "vidLama", Title: "Hujan Klasik", Privacy: "public",
			PublishedAt: taskNow.AddDate(0, 0, -20), ViewCount: 9000, LikeCount: 300},
		{ID: "vidJadwal", Title: "Hujan Besok", Privacy: "private",
			PublishedAt: taskNow.AddDate(0, 0, -2), PublishAt: taskNow.AddDate(0, 0, 1)},
		{ID: "vidTanpaData", Title: "Badai Sunyi", Privacy: "public",
			PublishedAt: taskNow.AddDate(0, 0, -3), ViewCount: 7, LikeCount: 1},
	}
	mock.reportMetrics = map[string]googleapi.VideoMetrics{
		"vidBaru": {Views: 40, EstimatedMinutesWatch: 600, AverageViewDuration: 754,
			AverageViewPercentage: 62.5, SubscribersGained: 3, Likes: 4},
		"vidLama": {Views: 5000, EstimatedMinutesWatch: 30000, AverageViewDuration: 900,
			AverageViewPercentage: 80.0, SubscribersGained: 120, Likes: 250},
	}
}

// Menu Laporan: default terbaru, angka analytics tampil, stok
// terjadwal terpisah, video tanpa analytics tetap tampil.
func TestLaporanDefaultTerbaruDanStok(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	operator := createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)

	resp, body := op.do(http.MethodGet, "/laporan", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /laporan = %d:\n%s", resp.StatusCode, body)
	}
	// Default terbaru: Hujan Terbaru sebelum Badai Sunyi sebelum Hujan Klasik.
	iBaru := strings.Index(body, "Hujan Terbaru")
	iSunyi := strings.Index(body, "Badai Sunyi")
	iLama := strings.Index(body, "Hujan Klasik")
	if !(iBaru >= 0 && iBaru < iSunyi && iSunyi < iLama) {
		t.Errorf("urutan default bukan terbaru:\n%s", body)
	}
	for _, want := range []string{"Performa Video", "Stok", "5.000", "62.5%", "12:34", "Hujan Besok", "1 video terjadwal", "telat 2-3 hari"} {
		if !strings.Contains(body, want) {
			t.Errorf("laporan tidak mengandung %q", want)
		}
	}
	// Query analytics: channel eksplisit, rentang 28 hari, dimensi video.
	mock.mu.Lock()
	q := mock.analyticsQuery
	mock.mu.Unlock()
	if q.Get("ids") != "channel==UC123" || q.Get("dimensions") != "video" ||
		q.Get("startDate") != "2026-11-25" || q.Get("endDate") != "2026-12-22" {
		t.Errorf("query analytics = %v", q)
	}
	_ = operator

	// Sort views tertinggi: Hujan Klasik di atas.
	_, body = op.do(http.MethodGet, "/laporan?urut=views", nil)
	if strings.Index(body, "Hujan Klasik") > strings.Index(body, "Hujan Terbaru") {
		t.Errorf("sort views tidak menaruh views tertinggi di atas")
	}
	// Sort persen: Klasik 80% di atas Terbaru 62.5%.
	_, body = op.do(http.MethodGet, "/laporan?urut=persen", nil)
	if strings.Index(body, "Hujan Klasik") > strings.Index(body, "Hujan Terbaru") {
		t.Errorf("sort persen salah")
	}
	// Cari judul menyaring.
	_, body = op.do(http.MethodGet, "/laporan?cari=klasik", nil)
	if !strings.Contains(body, "Hujan Klasik") || strings.Contains(body, "Badai Sunyi") {
		t.Errorf("cari judul tidak menyaring:\n%s", body)
	}
	// Cache: buka lagi tanpa segar tidak menambah hit playlistItems
	// untuk rentang yang sama (28), segar=1 menambah.
	mock.mu.Lock()
	hits := mock.reportHits
	mock.mu.Unlock()
	op.do(http.MethodGet, "/laporan", nil)
	mock.mu.Lock()
	if mock.reportHits != hits {
		t.Errorf("cache tidak dipakai: hits %d -> %d", hits, mock.reportHits)
	}
	mock.mu.Unlock()
	op.do(http.MethodGet, "/laporan?segar=1", nil)
	mock.mu.Lock()
	if mock.reportHits != hits+1 {
		t.Errorf("segar=1 harus ambil baru: hits %d -> %d", hits, mock.reportHits)
	}
	mock.mu.Unlock()
}

// Token lama tanpa scope analytics: laporan tetap tampil dengan pesan
// tautkan ulang, bukan error channel rusak.
func TestLaporanTanpaScopeAnalytics(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)
	mock.mu.Lock()
	mock.analyticsFail = true
	mock.mu.Unlock()

	resp, body := op.do(http.MethodGet, "/laporan", nil)
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "Tautkan ulang channel") ||
		!strings.Contains(body, "Hujan Terbaru") {
		t.Errorf("laporan tanpa analytics = %d:\n%s", resp.StatusCode, body)
	}
}

// RBAC: pengguna tidak bisa membuka laporan channel orang lain;
// admin bisa memilih channel.
func TestLaporanRBAC(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	operator := createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)
	ch, err := st.ChannelByOwner(context.Background(), operator.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := createAccount(t, st, "operator2")
	op2 := loginAccount(t, handler, "operator2")
	// Pengguna tanpa channel: pesan jelas, bukan data orang.
	resp, body := op2.do(http.MethodGet, "/laporan", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Belum ada channel") ||
		strings.Contains(body, "Hujan Terbaru") {
		t.Errorf("laporan pengguna tanpa channel = %d:\n%s", resp.StatusCode, body)
	}
	// Pengguna meminta channel orang lain: 404.
	resp, _ = op2.do(http.MethodGet, "/laporan?channel="+strconv.FormatInt(ch.ID, 10), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("laporan channel orang lain = %d, mau 404", resp.StatusCode)
	}
	// Admin memilih channel itu: tampil.
	resp, body = admin.do(http.MethodGet, "/laporan?channel="+strconv.FormatInt(ch.ID, 10), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Hujan Terbaru") {
		t.Errorf("laporan admin pilih channel = %d:\n%s", resp.StatusCode, body)
	}
	_ = other
}

// Pagination laporan: 30 video jadi 25 + 5, filter terjaga di URL
// Berikutnya, halaman di luar jangkauan kembali ke terakhir.
func TestLaporanPagination(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	mock.mu.Lock()
	for i := 0; i < 30; i++ {
		mock.reportVideos = append(mock.reportVideos, googleapi.VideoInfo{
			ID: "vid" + strconv.Itoa(i), Title: "Hujan Nomor " + strconv.Itoa(i),
			Privacy: "public", PublishedAt: taskNow.AddDate(0, 0, -i),
		})
	}
	mock.reportMetrics = map[string]googleapi.VideoMetrics{}
	mock.mu.Unlock()

	_, body := op.do(http.MethodGet, "/laporan?urut=views&rentang=7", nil)
	if !strings.Contains(body, "Halaman 1 dari 2") || !strings.Contains(body, "30 item") {
		t.Errorf("pagination halaman 1 tidak tampil:\n%s", body)
	}
	if !strings.Contains(body, "halaman=2") || !strings.Contains(body, "urut=views") ||
		!strings.Contains(body, "rentang=7") {
		t.Errorf("URL Berikutnya kehilangan filter:\n%s", body)
	}
	if strings.Count(body, "Hujan Nomor") != 25 {
		t.Errorf("halaman 1 memuat %d video, mau 25", strings.Count(body, "Hujan Nomor"))
	}
	if !strings.Contains(body, `<td class="row-no">1</td>`) ||
		!strings.Contains(body, `<td class="row-no">25</td>`) {
		t.Errorf("nomor urut halaman 1 harus 1..25:\n%s", body)
	}
	_, body = op.do(http.MethodGet, "/laporan?halaman=2", nil)
	if strings.Count(body, "Hujan Nomor") != 5 || !strings.Contains(body, "Halaman 2 dari 2") {
		t.Errorf("halaman 2 salah:\n%s", body)
	}
	// Nomor urut lanjut antar halaman, bukan reset.
	if !strings.Contains(body, `<td class="row-no">26</td>`) ||
		!strings.Contains(body, `<td class="row-no">30</td>`) ||
		strings.Contains(body, `<td class="row-no">1</td>`) {
		t.Errorf("nomor urut halaman 2 harus 26..30:\n%s", body)
	}
	_, body = op.do(http.MethodGet, "/laporan?halaman=99", nil)
	if !strings.Contains(body, "Halaman 2 dari 2") {
		t.Errorf("halaman 99 harus kembali ke terakhir:\n%s", body)
	}
}
