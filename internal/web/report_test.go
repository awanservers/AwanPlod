package web_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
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
			PublishedAt: taskNow.AddDate(0, 0, -20), ViewCount: 9000, LikeCount: 300,
			RegionBlocked: []string{"DE", "FR", "RU"}},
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
	mock.reportTraffic = map[string][]googleapi.TrafficSource{
		"vidLama": {{Source: "BROWSE", Views: 620}, {Source: "SEARCH", Views: 210}, {Source: "SUGGESTED", Views: 170}},
		"vidBaru": {{Source: "SEARCH", Views: 30}, {Source: "BROWSE", Views: 10}},
	}
	mock.subsTotal = 12345
	mock.subsGained = 200
	mock.subsLost = 44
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

// Laporan v2: impressions + CTR tertimbang dari Reporting API,
// restriksi, header subscriber, sumber traffic top-2, sort baru.
// Backfill periode sama dengan createTime lebih baru menang.
func TestLaporanImpressionsRestriksiTrafficSubscriber(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)
	mock.mu.Lock()
	mock.reachJobExists = true
	mock.reachReports = []map[string]any{
		// Periode 2026-12-20 versi lama (backfill): harus kalah.
		{"id": "repLama", "startTime": "2026-12-20T00:00:00Z", "endTime": "2026-12-21T00:00:00Z", "createTime": "2026-12-21T08:00:00Z"},
		{"id": "repBaru", "startTime": "2026-12-20T00:00:00Z", "endTime": "2026-12-21T00:00:00Z", "createTime": "2026-12-22T08:00:00Z"},
		{"id": "rep21", "startTime": "2026-12-21T00:00:00Z", "endTime": "2026-12-22T00:00:00Z", "createTime": "2026-12-22T08:00:00Z"},
	}
	header := "date,channel_id,video_id,video_thumbnail_impressions,video_thumbnail_impressions_ctr\n"
	mock.reachCSV = map[string]string{
		"repLama": header + "2026-12-20,UC123,vidLama,999999,0.5\n",
		// vidLama: 1000 imp CTR 10% + 9000 imp CTR 2% = 10000 imp,
		// klik 100+180=280, CTR tertimbang 2.8% (bukan rata-rata 6%).
		"repBaru": header + "2026-12-20,UC123,vidLama,1000,0.1\n2026-12-20,UC123,vidBaru,100,0.2\n",
		"rep21":   header + "2026-12-21,UC123,vidLama,9000,0.02\n",
	}
	mock.mu.Unlock()

	resp, body := op.do(http.MethodGet, "/laporan", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /laporan = %d:\n%s", resp.StatusCode, body)
	}
	// Sinkron impressions jalan di latar: muat segar sampai data
	// tersimpan tampil.
	for i := 0; i < 50 && !strings.Contains(body, "10.000"); i++ {
		time.Sleep(100 * time.Millisecond)
		_, body = op.do(http.MethodGet, "/laporan?segar=1", nil)
	}
	for _, want := range []string{
		"Impressions", "CTR", "10.000", "2.8%", // vidLama tertimbang
		"Diblokir di 3 negara",                  // restriksi vidLama
		"Beranda 62% · Pencarian 21%",           // traffic top-2 vidLama
		"Subscriber 12.345", "28 hari &#43;156", // header subscriber
		"klaim Content ID yang tidak memblokir tidak terlihat via API",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("laporan v2 tidak mengandung %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "999.999") || strings.Contains(body, "menunggu data") {
		t.Errorf("backfill lama menang atau status menunggu salah:\n%s", body)
	}
	// Sort impressions: vidLama (10000) di atas vidBaru (100).
	_, body = op.do(http.MethodGet, "/laporan?urut=impressions", nil)
	if strings.Index(body, "Hujan Klasik") > strings.Index(body, "Hujan Terbaru") {
		t.Errorf("sort impressions salah")
	}
	// Sort CTR: vidBaru 20% di atas vidLama 2.8%.
	_, body = op.do(http.MethodGet, "/laporan?urut=ctr", nil)
	if strings.Index(body, "Hujan Terbaru") > strings.Index(body, "Hujan Klasik") {
		t.Errorf("sort CTR salah")
	}
	// Muat ulang: job tidak dibuat lagi, laporan tidak dobel.
	op.do(http.MethodGet, "/laporan?segar=1", nil)
	mock.mu.Lock()
	creates := mock.reachJobCreates
	mock.mu.Unlock()
	if creates != 0 {
		t.Errorf("job reach dibuat %d kali padahal sudah ada", creates)
	}
	_, body = op.do(http.MethodGet, "/laporan", nil)
	if !strings.Contains(body, "10.000") {
		t.Errorf("impressions berubah sesudah sinkron ulang (dobel?):\n%s", body)
	}
}

// Job reach belum ada: dibuat sekali, kolom menunggu data dengan
// catatan 48 jam, laporan lain tetap tampil.
func TestLaporanReachMenungguData(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)

	resp, body := op.do(http.MethodGet, "/laporan", nil)
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "menunggu data") ||
		!strings.Contains(body, "Job dibuat 22 Des 2026 17:00 WIB") ||
		!strings.Contains(body, "siap maks 24 Des 2026 17:00 WIB") ||
		!strings.Contains(body, "Hujan Terbaru") {
		t.Errorf("laporan menunggu reach = %d:\n%s", resp.StatusCode, body)
	}
	op.do(http.MethodGet, "/laporan?segar=1", nil)
	mock.mu.Lock()
	creates := mock.reachJobCreates
	mock.mu.Unlock()
	if creates != 1 {
		t.Errorf("job reach dibuat %d kali, mau tepat 1", creates)
	}
}

// Job lama dari sebelum instalasi ulang tetap dipakai Google:
// panel harus menyebut tanggal job aslinya dan tidak mengulang
// janji 48 jam dari setup ulang.
func TestLaporanReachJobLamaLewat48Jam(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)
	mock.mu.Lock()
	mock.reachJobExists = true
	mock.reachJobCreate = "2026-12-19T04:48:00Z" // 11:48 WIB, >48 jam sebelum taskNow
	mock.mu.Unlock()

	resp, body := op.do(http.MethodGet, "/laporan", nil)
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "job YouTube Reporting API sudah dibuat 19 Des 2026 11:48 WIB") ||
		!strings.Contains(body, "lebih dari 48 jam lalu") ||
		!strings.Contains(body, "instalasi ulang AwanPlod tidak mengulang jam 48 jamnya") {
		t.Errorf("catatan job lama salah = %d:\n%s", resp.StatusCode, body)
	}
	mock.mu.Lock()
	creates := mock.reachJobCreates
	mock.mu.Unlock()
	if creates != 0 {
		t.Errorf("job lama dibuat ulang %d kali", creates)
	}
}

// Cache laporan lewat TTL: halaman menyajikan data lama seketika dan
// memperbarui di latar, bukan menunggu panggilan Google lagi. Buka
// berikutnya sesudah refresh selesai menampilkan data baru.
func TestLaporanCacheBasiRefreshLatar(t *testing.T) {
	var clockMu sync.Mutex
	now := taskNow
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")
	linkChannel(t, op)
	seedReport(mock)

	if _, body := op.do(http.MethodGet, "/laporan", nil); !strings.Contains(body, "Hujan Terbaru") {
		t.Fatalf("buka pertama tidak menampilkan data awal:\n%s", body)
	}
	mock.mu.Lock()
	hits := mock.reportHits
	mock.reportVideos[0].Title = "Hujan Paling Baru"
	mock.mu.Unlock()

	// Lewat TTL 30 menit: respons masih data lama (tidak menunggu),
	// refresh latar jalan satu kali.
	clockMu.Lock()
	now = taskNow.Add(31 * time.Minute)
	clockMu.Unlock()
	_, body := op.do(http.MethodGet, "/laporan", nil)
	if !strings.Contains(body, "Hujan Terbaru") || strings.Contains(body, "Hujan Paling Baru") {
		t.Errorf("cache basi harus disajikan dulu:\n%s", body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mock.mu.Lock()
		done := mock.reportHits == hits+1
		mock.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("refresh latar cache laporan tidak jalan")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Beri kesempatan cache terisi sesudah hit tercatat, lalu buka lagi:
	// data baru tampil tanpa panggilan tambahan.
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, body = op.do(http.MethodGet, "/laporan", nil)
		if strings.Contains(body, "Hujan Paling Baru") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("data hasil refresh latar tidak tampil:\n%s", body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mock.mu.Lock()
	if mock.reportHits != hits+1 {
		t.Errorf("refresh latar harus tepat sekali: hits %d -> %d", hits, mock.reportHits)
	}
	mock.mu.Unlock()
}
