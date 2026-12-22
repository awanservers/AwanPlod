package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/web"
)

// taskNow adalah jam palsu tes tugas: 22 Des 2026 10:00 UTC = 17:00 WIB.
var taskNow = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func newTaskTestServer(t *testing.T) (*store.Store, http.Handler) {
	t.Helper()
	st, handler, _ := newTaskTestServerMock(t)
	return st, handler
}

func newTaskTestServerMock(t *testing.T) (*store.Store, http.Handler, *mockGoogle) {
	t.Helper()
	return newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
}

// seedChannel menanam satu channel terhubung langsung di store
// (alur OAuth-nya sudah dites terpisah). File Drive tidak ditautkan:
// link berbagi anyone-with-link.
func seedChannel(t *testing.T, st *store.Store) (channelID int64) {
	t.Helper()
	admin, err := st.UserByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := st.UpsertChannel(context.Background(), "UC123", "Channel Musik", "", "v1.token-channel", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ch.ID
}

func validTaskForm(csrf string, channelID int64, fileID string) url.Values {
	return url.Values{
		"csrf_token":         {csrf},
		"channel_id":         {strconv.FormatInt(channelID, 10)},
		"drive_video":        {"https://drive.google.com/file/d/" + fileID + "/view?usp=sharing"},
		"drive_thumbnail":    {""},
		"title":              {"Musik Santai untuk Belajar"},
		"description":        {"Musik instrumental pelan.\nSelamat mendengarkan."},
		"tags":               {"musik santai, instrumental, belajar"},
		"category_id":        {"10"},
		"made_for_kids":      {"tidak"},
		"contains_synthetic": {"ya"},
		"publish_date":       {"2026-12-23"},
		"publish_time":       {"09:00"},
		"timezone":           {"WIB"},
	}
}

// submitTask mengambil CSRF dari form lalu POST /tugas.
func submitTask(t *testing.T, c *client, form url.Values) (*http.Response, string) {
	t.Helper()
	_, body := c.do(http.MethodGet, "/tugas/baru", nil)
	form.Set("csrf_token", csrfFrom(t, body))
	return c.do(http.MethodPost, "/tugas", form)
}

func mustCreateTask(t *testing.T, c *client, form url.Values) int64 {
	t.Helper()
	resp, body := submitTask(t, c, form)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /tugas = %d, mau 303:\n%s", resp.StatusCode, body)
	}
	location := resp.Header.Get("Location")
	var id int64
	if _, err := fmt.Sscanf(location, "/tugas/%d?flash=tugas-dibuat", &id); err != nil || id == 0 {
		t.Fatalf("redirect buat tugas = %q", location)
	}
	return id
}

func TestBuatTugasSuksesDashboardDetailDanPolling(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	resp, body := admin.do(http.MethodGet, "/tugas/baru", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /tugas/baru = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Channel Musik", "Siapa saja yang memiliki link", "private",
		"made for kids", "konten sintetis", "WIB (UTC+7)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("form tugas tidak memuat %q", want)
		}
	}
	if strings.Contains(body, `name="privacy"`) {
		t.Error("form tugas tidak boleh punya pilihan privacy")
	}

	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("drive_thumbnail", "https://drive.google.com/open?id=1ThumbnailFileIdPanjang12")
	id := mustCreateTask(t, admin, form)

	task, err := st.TaskByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	// 23 Des 09:00 WIB = 02:00 UTC.
	if want := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC); !task.PublishAt.Equal(want) {
		t.Errorf("publish_at = %v, mau %v", task.PublishAt, want)
	}
	if task.Status != store.TaskQueued || task.DriveVideoFileID != "1VideoFileIdPanjang123456" ||
		task.DriveThumbnailFileID != "1ThumbnailFileIdPanjang12" ||
		task.CategoryID != "10" || task.MadeForKids || !task.ContainsSynthetic ||
		len(task.Tags) != 3 || task.ChannelTitle != "Channel Musik" {
		t.Errorf("tugas tersimpan = %+v", task)
	}

	resp, body = admin.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / = %d", resp.StatusCode)
	}
	// Progress 0% tidak ditampilkan: bar hanya selagi upload jalan.
	for _, want := range []string{"Musik Santai untuk Belajar", "Antre", "Channel Musik", "23 Des 2026 09:00 WIB"} {
		if !strings.Contains(body, want) {
			t.Errorf("beranda tidak memuat %q", want)
		}
	}

	resp, body = admin.do(http.MethodGet, fmt.Sprintf("/tugas/%d", id), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET detail = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Musik", "Made for kids", "Konten sintetis/AI",
		"musik santai, instrumental, belajar", "Batalkan Tugas", "Edit Jadwal",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("detail tidak memuat %q", want)
		}
	}

	// Polling JSON: bentuk + header.
	resp, body = admin.do(http.MethodGet, "/api/tugas", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tugas = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type polling = %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control polling = %q, mau no-store", cc)
	}
	var payload struct {
		Tasks []struct {
			ID              int64  `json:"id"`
			Title           string `json:"title"`
			Status          string `json:"status"`
			StatusLabel     string `json:"status_label"`
			ProgressPercent int    `json:"progress_percent"`
			ChannelTitle    string `json:"channel_title"`
			PublishAt       string `json:"publish_at"`
			PublishAtWIB    string `json:"publish_at_wib"`
			StudioURL       string `json:"studio_url"`
			ErrorMessage    string `json:"error_message"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("JSON polling tidak valid: %v\n%s", err, body)
	}
	if len(payload.Tasks) != 1 || payload.Tasks[0].ID != id ||
		payload.Tasks[0].Status != "antre" || payload.Tasks[0].StatusLabel != "Antre" ||
		payload.Tasks[0].PublishAt != "2026-12-23T02:00:00Z" ||
		payload.Tasks[0].PublishAtWIB != "23 Des 2026 09:00 WIB" {
		t.Errorf("polling = %+v", payload.Tasks)
	}
}

func TestValidasiFormTugasPerFieldNilaiDipertahankan(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("drive_video", "https://example.com/file/d/1VideoFileIdPanjang123456/view")
	form.Set("title", strings.Repeat("J", 101))
	form.Set("description", "deskripsi <b>jahat</b>")
	form.Set("tags", "tag <satu>")
	form.Set("category_id", "999")
	form.Del("made_for_kids")
	form.Del("contains_synthetic")
	// 22 Des 17:30 WIB = 30 menit dari taskNow (17:00 WIB): terlalu dekat.
	form.Set("publish_date", "2026-12-22")
	form.Set("publish_time", "17:30")

	resp, body := submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /tugas invalid = %d, mau 400:\n%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		"Link video tidak dikenali",
		"Judul maksimal 100 karakter",
		"Deskripsi tidak boleh mengandung",
		"Tag tidak boleh mengandung",
		"Pilih kategori video",
		"Pilih deklarasi made for kids",
		"Pilih deklarasi konten sintetis/AI",
		"minimal 60 menit",
		// Nilai form dipertahankan.
		strings.Repeat("J", 101),
		`value="2026-12-22"`, `value="17:30"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("respons validasi tidak memuat %q", want)
		}
	}
	tasks, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil || len(tasks) != 0 {
		t.Errorf("tugas invalid ikut tersimpan: %v %v", tasks, err)
	}
}

func TestValidasiJudulDeskripsiBatasByte(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	// Judul dengan < ditolak walau pendek.
	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("title", "Judul <script>")
	resp, body := submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Judul tidak boleh mengandung") {
		t.Errorf("judul < = %d:\n%s", resp.StatusCode, body)
	}

	// Deskripsi 5001 byte (karakter multibyte dihitung byte) ditolak;
	// tepat 5000 byte diterima.
	form = validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("description", strings.Repeat("é", 2500)+"a") // 5001 byte
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Deskripsi maksimal 5000 byte") {
		t.Errorf("deskripsi 5001 byte = %d", resp.StatusCode)
	}
	form.Set("description", strings.Repeat("é", 2500)) // tepat 5000 byte
	mustCreateTask(t, admin, form)

	// Emoji 4 byte: 1250 emoji tepat 5000 byte diterima, +1 byte ditolak.
	form = validTaskForm("", channelID, "2VideoFileIdPanjang123456")
	form.Set("description", strings.Repeat("😀", 1250)+"a")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Deskripsi maksimal 5000 byte") {
		t.Errorf("deskripsi emoji 5004 byte = %d", resp.StatusCode)
	}
	form.Set("description", strings.Repeat("😀", 1250))
	mustCreateTask(t, admin, form)

	// Deskripsi dengan < > ditolak.
	form = validTaskForm("", channelID, "3VideoFileIdPanjang123456")
	form.Set("description", "Halo <b>dunia</b>")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Deskripsi tidak boleh mengandung") {
		t.Errorf("deskripsi < > = %d", resp.StatusCode)
	}

	// Judul tepat 100 karakter diterima, 101 ditolak.
	form = validTaskForm("", channelID, "4VideoFileIdPanjang123456")
	form.Set("title", strings.Repeat("a", 101))
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Judul maksimal 100 karakter") {
		t.Errorf("judul 101 = %d", resp.StatusCode)
	}
	form.Set("title", strings.Repeat("a", 100))
	mustCreateTask(t, admin, form)
}

func TestJadwalZonaWitaWitKonversiUTC(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	for zone, wantHour := range map[string]int{"WITA": 1, "WIT": 0} {
		form := validTaskForm("", channelID, "1Video"+zone+"FileIdPanjang12")
		form.Set("timezone", zone)
		id := mustCreateTask(t, admin, form)
		task, err := st.TaskByID(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		want := time.Date(2026, 12, 23, wantHour, 0, 0, 0, time.UTC)
		if !task.PublishAt.Equal(want) || task.Timezone != zone {
			t.Errorf("%s: publish_at = %v zona %s, mau %v", zone, task.PublishAt, task.Timezone, want)
		}
	}
}

func TestDuplikatDitolakSesudahBatalBolehLagi(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	id := mustCreateTask(t, admin, validTaskForm("", channelID, "1VideoFileIdPanjang123456"))

	resp, body := submitTask(t, admin, validTaskForm("", channelID, "1VideoFileIdPanjang123456"))
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "sudah punya tugas aktif") {
		t.Fatalf("duplikat = %d:\n%s", resp.StatusCode, body)
	}

	_, detail := admin.do(http.MethodGet, fmt.Sprintf("/tugas/%d", id), nil)
	resp, _ = admin.do(http.MethodPost, fmt.Sprintf("/tugas/%d/batal", id),
		url.Values{"csrf_token": {csrfFrom(t, detail)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("batal = %d, mau 303", resp.StatusCode)
	}
	task, _ := st.TaskByID(context.Background(), id)
	if task.Status != store.TaskCancelled {
		t.Fatalf("status sesudah batal = %s", task.Status)
	}

	// Sesudah dibatalkan file yang sama boleh dibuatkan tugas baru.
	mustCreateTask(t, admin, validTaskForm("", channelID, "1VideoFileIdPanjang123456"))
}

func TestTanpaChannelTidakBisaBuatTugas(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)

	resp, body := admin.do(http.MethodGet, "/tugas/baru", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET form tanpa tautan = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Belum ada channel YouTube yang terhubung",
		"disabled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("form tanpa tautan tidak memuat %q", want)
		}
	}
	resp, body = submitTask(t, admin, validTaskForm("", 1, "1VideoFileIdPanjang123456"))
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "Belum ada channel YouTube yang terhubung") {
		t.Errorf("POST tanpa channel = %d:\n%s", resp.StatusCode, body)
	}

	// Channel ada tetapi statusnya perlu tautkan ulang: tidak
	// ditawarkan dan POST yang menyebutnya tetap ditolak.
	channelID := seedChannel(t, st)
	if err := st.UpdateChannelStatus(context.Background(), channelID,
		store.StatusNeedsRelink, "izin mati"); err != nil {
		t.Fatal(err)
	}
	_, body = admin.do(http.MethodGet, "/tugas/baru", nil)
	if strings.Contains(body, ">Channel Musik</option>") {
		t.Error("channel tidak terhubung ikut ditawarkan di form")
	}
	resp, body = submitTask(t, admin, validTaskForm("", channelID, "1VideoFileIdPanjang123456"))
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "Belum ada channel YouTube yang terhubung") {
		t.Errorf("POST channel putus = %d:\n%s", resp.StatusCode, body)
	}
}

// Link privat (probe menjawab halaman HTML login) ditolak saat tugas
// dibuat dengan pesan anyone-with-link, tugas tidak tersimpan.
// Resource key dari link tersimpan bersama tugas.
func TestLinkPrivatDitolakSaatBuatTugasResourceKeyTersimpan(t *testing.T) {
	st, handler, mock := newTaskTestServerMock(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	mock.mu.Lock()
	mock.privateFileIDs["1VideoPrivatFileIdPanjang1"] = true
	mock.mu.Unlock()
	form := validTaskForm("", channelID, "1VideoPrivatFileIdPanjang1")
	resp, body := submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "Siapa saja yang memiliki link") {
		t.Fatalf("link privat = %d, mau 400 anyone-with-link:\n%s", resp.StatusCode, body)
	}
	tasks, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 0 {
		t.Fatalf("link privat tidak boleh menyimpan tugas, ada %d", len(tasks))
	}

	// Link dengan resourcekey: tersimpan untuk video + thumbnail.
	form = validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("drive_video", "https://drive.google.com/file/d/1VideoFileIdPanjang123456/view?usp=sharing&resourcekey=rk-video-1")
	form.Set("drive_thumbnail", "https://drive.google.com/open?id=1ThumbnailFileIdPanjang12&resourcekey=rk-thumb-1")
	id := mustCreateTask(t, admin, form)
	task, _ := st.TaskByID(context.Background(), id)
	if task.DriveVideoResourceKey != "rk-video-1" || task.DriveThumbnailResourceKey != "rk-thumb-1" {
		t.Errorf("resource key tersimpan = %q / %q", task.DriveVideoResourceKey, task.DriveThumbnailResourceKey)
	}
}

func TestOperatorHanyaTugasSendiri(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	hash, err := auth.HashPassword("kata-sandi-operator-123")
	if err != nil {
		t.Fatal(err)
	}
	operatorUser, err := st.CreateUser(context.Background(), "operator", hash, store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	// RBAC: operator punya channel sendiri; form-nya terkunci ke sana.
	opChannel, err := st.UpsertChannel(context.Background(), "UC999", "Channel Operator", "", "v1.token-operator", operatorUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	operator := newClient(t, handler)
	if resp := login(t, operator, "operator", "kata-sandi-operator-123"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login operator = %d", resp.StatusCode)
	}

	adminForm := validTaskForm("", channelID, "1VideoAdminFileIdPanjang1")
	adminForm.Set("title", "Tugas Milik Admin")
	adminTaskID := mustCreateTask(t, admin, adminForm)

	opForm := validTaskForm("", opChannel.ID, "1VideoOperatorFileIdPanj1")
	opForm.Set("title", "Tugas Milik Operator")
	opTaskID := mustCreateTask(t, operator, opForm)

	// Beranda + polling operator hanya tugasnya.
	_, body := operator.do(http.MethodGet, "/", nil)
	if !strings.Contains(body, "Tugas Milik Operator") || strings.Contains(body, "Tugas Milik Admin") {
		t.Errorf("beranda operator bocor:\n%s", body)
	}
	_, body = operator.do(http.MethodGet, "/api/tugas", nil)
	if strings.Contains(body, "Tugas Milik Admin") {
		t.Errorf("polling operator bocor: %s", body)
	}

	// Detail + tindakan atas tugas admin: 404 (bukan 403).
	resp, _ := operator.do(http.MethodGet, fmt.Sprintf("/tugas/%d", adminTaskID), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("detail tugas admin oleh operator = %d, mau 404", resp.StatusCode)
	}
	_, opDetail := operator.do(http.MethodGet, fmt.Sprintf("/tugas/%d", opTaskID), nil)
	resp, _ = operator.do(http.MethodPost, fmt.Sprintf("/tugas/%d/batal", adminTaskID),
		url.Values{"csrf_token": {csrfFrom(t, opDetail)}})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("batal tugas admin oleh operator = %d, mau 404", resp.StatusCode)
	}
	task, _ := st.TaskByID(context.Background(), adminTaskID)
	if task.Status != store.TaskQueued {
		t.Errorf("tugas admin berubah oleh operator: %s", task.Status)
	}

	// Admin melihat semua; operator tetap 403 halaman admin.
	_, body = admin.do(http.MethodGet, "/", nil)
	if !strings.Contains(body, "Tugas Milik Admin") || !strings.Contains(body, "Tugas Milik Operator") {
		t.Error("beranda admin harus memuat semua tugas")
	}
	for _, path := range []string{"/pengaturan", "/pengguna"} {
		resp, _ := operator.do(http.MethodGet, path, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("operator GET %s = %d, mau 403", path, resp.StatusCode)
		}
	}
}

func TestEditJadwalBatalUlangiAturanStatus(t *testing.T) {
	st, handler := newTaskTestServer(t)
	ctx := context.Background()
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)
	id := mustCreateTask(t, admin, validTaskForm("", channelID, "1VideoFileIdPanjang123456"))
	detailPath := fmt.Sprintf("/tugas/%d", id)

	postAction := func(action string, form url.Values) (*http.Response, string) {
		_, detail := admin.do(http.MethodGet, detailPath, nil)
		form.Set("csrf_token", csrfFrom(t, detail))
		return admin.do(http.MethodPost, detailPath+"/"+action, form)
	}

	// Edit jadwal terlalu dekat ditolak, nilai dipertahankan.
	resp, body := postAction("jadwal", url.Values{
		"publish_date": {"2026-12-22"}, "publish_time": {"17:30"}, "timezone": {"WIB"},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "minimal 60 menit") ||
		!strings.Contains(body, `value="17:30"`) {
		t.Errorf("edit jadwal mepet = %d:\n%s", resp.StatusCode, body)
	}
	// Edit jadwal sah (WITA): 24 Des 10:00 WITA = 02:00 UTC.
	resp, _ = postAction("jadwal", url.Values{
		"publish_date": {"2026-12-24"}, "publish_time": {"10:00"}, "timezone": {"WITA"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit jadwal sah = %d", resp.StatusCode)
	}
	task, _ := st.TaskByID(ctx, id)
	if want := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC); !task.PublishAt.Equal(want) || task.Timezone != "WITA" {
		t.Errorf("jadwal sesudah edit = %v %s, mau %v WITA", task.PublishAt, task.Timezone, want)
	}

	// Sedang diupload worker: edit jadwal 409; batal boleh (Task 4,
	// worker berhenti di batas chunk) — diuji sesudah alur ulangi di
	// bawah agar tugas yang sama tetap bisa dipakai.
	if err := st.UpdateTaskStatus(ctx, id, store.TaskUploading, 55, ""); err != nil {
		t.Fatal(err)
	}
	resp, _ = postAction("jadwal", url.Values{
		"publish_date": {"2026-12-25"}, "publish_time": {"09:00"}, "timezone": {"WIB"},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("edit jadwal saat mengupload = %d, mau 409", resp.StatusCode)
	}

	// Gagal dengan jadwal sudah lewat: ulangi ditolak sampai jadwal
	// diedit; sesudah edit ulangi berhasil kembali antre.
	if err := st.UpdateTaskStatus(ctx, id, store.TaskFailed, 55, "jaringan putus"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskSchedule(ctx, id, taskNow.Add(-time.Hour), "WIB"); err != nil {
		t.Fatal(err)
	}
	resp, body = postAction("ulangi", url.Values{})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Edit jadwal") {
		t.Errorf("ulangi jadwal lewat = %d:\n%s", resp.StatusCode, body)
	}
	resp, _ = postAction("jadwal", url.Values{
		"publish_date": {"2026-12-25"}, "publish_time": {"09:00"}, "timezone": {"WIB"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("edit jadwal tugas gagal = %d", resp.StatusCode)
	}
	resp, _ = postAction("ulangi", url.Values{})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ulangi sesudah edit jadwal = %d", resp.StatusCode)
	}
	task, _ = st.TaskByID(ctx, id)
	if task.Status != store.TaskQueued || task.ProgressPercent != 0 || task.ErrorMessage != "" {
		t.Errorf("sesudah ulangi = %+v", task)
	}

	// Perlu perhatian karena channel tidak terhubung: ulangi 409.
	if err := st.UpdateTaskStatus(ctx, id, store.TaskNeedsAttention, 0, "kuota habis"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateChannelStatus(ctx, channelID, store.StatusProblem, "cek gagal"); err != nil {
		t.Fatal(err)
	}
	resp, body = postAction("ulangi", url.Values{})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "tidak terhubung") {
		t.Errorf("ulangi channel putus = %d:\n%s", resp.StatusCode, body)
	}

	// Batal selagi worker mengupload (video belum ada): boleh, worker
	// berhenti di batas chunk.
	if err := st.UpdateTaskStatus(ctx, id, store.TaskUploading, 55, ""); err != nil {
		t.Fatal(err)
	}
	resp, _ = postAction("batal", url.Values{})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("batal saat mengupload = %d, mau 303", resp.StatusCode)
	}
	task, _ = st.TaskByID(ctx, id)
	if task.Status != store.TaskCancelled {
		t.Errorf("sesudah batal saat upload = %+v", task)
	}
}

func TestCSRFFormTugasDanTindakan(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	// POST /tugas tanpa token dan dengan token palsu: 403, tidak ada tugas.
	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Del("csrf_token")
	resp, _ := admin.do(http.MethodPost, "/tugas", form)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /tugas tanpa CSRF = %d, mau 403", resp.StatusCode)
	}
	form.Set("csrf_token", "palsu")
	resp, _ = admin.do(http.MethodPost, "/tugas", form)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /tugas CSRF palsu = %d, mau 403", resp.StatusCode)
	}
	if tasks, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Errorf("POST tanpa CSRF membuat tugas: %v", tasks)
	}

	id := mustCreateTask(t, admin, validTaskForm("", channelID, "1VideoFileIdPanjang123456"))
	resp, _ = admin.do(http.MethodPost, fmt.Sprintf("/tugas/%d/batal", id), url.Values{})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("batal tanpa CSRF = %d, mau 403", resp.StatusCode)
	}
	task, _ := st.TaskByID(context.Background(), id)
	if task.Status != store.TaskQueued {
		t.Errorf("tugas terbatalkan tanpa CSRF: %s", task.Status)
	}
}

// Minor: judul/tag berbaris-baru ditolak, jadwal >2 tahun ditolak,
// dashboard kosong tetap polling.
func TestValidasiMinorJudulTagJadwalDanPollingKosong(t *testing.T) {
	st, handler := newTaskTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	// Dashboard kosong: daftar tugas tetap dirender agar polling jalan.
	resp, body := admin.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="task-list"`) ||
		!strings.Contains(body, "Belum ada tugas") {
		t.Errorf("beranda kosong harus tetap punya task-list untuk polling:\n%s", body)
	}
	// Polling membersihkan error lama dari baris.
	resp, body = admin.do(http.MethodGet, "/static/app.js", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "error.remove()") {
		t.Errorf("app.js harus membersihkan error lama saat error_message kosong")
	}

	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("title", "Judul\nDua Baris")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Judul tidak boleh mengandung baris baru") {
		t.Errorf("judul berbaris-baru = %d:\n%s", resp.StatusCode, body)
	}

	form = validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("tags", "musik\nsantai, instrumental")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Tag tidak boleh mengandung baris baru") {
		t.Errorf("tag berbaris-baru = %d:\n%s", resp.StatusCode, body)
	}

	// taskNow 22 Des 2026; jadwal 2029 lebih dari 2 tahun.
	form = validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("publish_date", "2029-01-01")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "maksimal 2 tahun") {
		t.Errorf("jadwal >2 tahun = %d:\n%s", resp.StatusCode, body)
	}
	if tasks, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Errorf("tugas invalid ikut tersimpan: %v", tasks)
	}
}

// M3 end-to-end: gagal thumbnail -> ulangi -> channel diputus ->
// taut ulang channel sama -> tugas lanjut antre, duplikat ditolak,
// batal tetap dilarang karena video sudah di YouTube.
func TestTugasYatimBerVideoLanjutSesudahTautUlangWeb(t *testing.T) {
	st, handler := newTaskTestServer(t)
	ctx := context.Background()
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	channelID := seedChannel(t, st)

	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	// Jadwal jauh agar layak terhadap jam palsu web maupun jam asli
	// store saat penyambungan kembali memeriksa lead time.
	form.Set("publish_date", "2027-12-23")
	id := mustCreateTask(t, admin, form)
	detailPath := fmt.Sprintf("/tugas/%d", id)
	postAction := func(action string) (*http.Response, string) {
		_, detail := admin.do(http.MethodGet, detailPath, nil)
		return admin.do(http.MethodPost, detailPath+"/"+action,
			url.Values{"csrf_token": {csrfFrom(t, detail)}})
	}

	// Video terupload, thumbnail gagal.
	if err := st.RecordTaskYouTubeVideo(ctx, id, "ytVideo123", "https://studio.youtube.com/video/ytVideo123/edit"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTaskStatus(ctx, id, store.TaskFailed, 90, "thumbnail ditolak"); err != nil {
		t.Fatal(err)
	}
	resp, _ := postAction("ulangi")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ulangi gagal thumbnail = %d, mau 303", resp.StatusCode)
	}
	// Channel diputus selagi antre: perlu perhatian yatim.
	if err := st.DeleteChannel(ctx, channelID); err != nil {
		t.Fatal(err)
	}
	task, _ := st.TaskByID(ctx, id)
	if task.Status != store.TaskNeedsAttention || task.ChannelID != 0 {
		t.Fatalf("yatim = %+v", task)
	}
	resp, body := postAction("ulangi")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Tautkan ulang") {
		t.Errorf("ulangi yatim = %d:\n%s", resp.StatusCode, body)
	}
	resp, _ = postAction("batal")
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("batal tugas ber-video = %d, mau 409", resp.StatusCode)
	}
	// Detail tetap menawarkan edit jadwal + ulangi, bukan batal.
	_, body = admin.do(http.MethodGet, detailPath, nil)
	if !strings.Contains(body, "Edit Jadwal") || !strings.Contains(body, "Ulangi Tugas") ||
		strings.Contains(body, "Batalkan Tugas") {
		t.Errorf("detail yatim ber-video salah menawarkan tindakan:\n%s", body)
	}

	// Taut ulang channel yang sama: tersambung + kembali antre.
	adminUser, err := st.UserByUsername(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	relinked, err := st.UpsertChannel(ctx, "UC123", "Channel Musik", "", "v1.token-baru", adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	task, _ = st.TaskByID(ctx, id)
	if task.Status != store.TaskQueued || task.ChannelID != relinked.ID ||
		task.YouTubeVideoID != "ytVideo123" {
		t.Fatalf("sesudah taut ulang = %+v", task)
	}
	// File yang sama tidak bisa dibuatkan duplikat di channel itu.
	dup := validTaskForm("", relinked.ID, "1VideoFileIdPanjang123456")
	dup.Set("publish_date", "2027-12-23")
	resp, body = submitTask(t, admin, dup)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "sudah punya tugas aktif") {
		t.Errorf("duplikat sesudah tersambung = %d:\n%s", resp.StatusCode, body)
	}
}
