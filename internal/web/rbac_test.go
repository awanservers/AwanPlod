package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/store"
	"github.com/awanservers/AwanPlod/internal/web"
)

func createAccount(t *testing.T, st *store.Store, username string) store.User {
	t.Helper()
	hash, err := auth.HashPassword("kata-sandi-" + username + "-123")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(context.Background(), username, hash, store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func loginAccount(t *testing.T, handler http.Handler, username string) *client {
	t.Helper()
	c := newClient(t, handler)
	if resp := login(t, c, username, "kata-sandi-"+username+"-123"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login %s = %d, mau 303", username, resp.StatusCode)
	}
	return c
}

// startLinkFor memulai penautan dengan target_user_id eksplisit
// (jalur admin memasangkan ke akun tujuan).
func startLinkFor(t *testing.T, c *client, targetID int64) string {
	t.Helper()
	_, body := c.do(http.MethodGet, "/channel", nil)
	resp, respBody := c.do(http.MethodPost, "/channel/tautkan", url.Values{
		"csrf_token":     {csrfFrom(t, body)},
		"target_user_id": {strconv.FormatInt(targetID, 10)},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST tautkan untuk %d = %d, mau 303:\\n%s", targetID, resp.StatusCode, respBody)
	}
	authURL, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return authURL.Query().Get("state")
}

func setMockChannels(mock *mockGoogle, channels ...googleapi.Channel) {
	mock.mu.Lock()
	mock.channels = channels
	mock.mu.Unlock()
}

// Pengguna menautkan channel-nya sendiri; sesudah itu form terkunci,
// tautkan kedua ditolak, dan channel yang sama tidak bisa ditautkan
// untuk akun lain.
func TestPenggunaTautkanSendiriSatuChannel(t *testing.T) {
	st, handler, mock := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	operator := createAccount(t, st, "operator")
	op := loginAccount(t, handler, "operator")

	// Tanpa channel: form tugas pesan jelas, tombol mati.
	resp, body := op.do(http.MethodGet, "/tugas/baru", nil)
	if resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "belum terikat channel") ||
		!strings.Contains(body, "disabled") {
		t.Fatalf("form pengguna tanpa channel = %d:\\n%s", resp.StatusCode, body)
	}
	// Halaman channel menawarkan tautkan sendiri.
	_, body = op.do(http.MethodGet, "/channel", nil)
	if !strings.Contains(body, "Tautkan Channel Saya") {
		t.Errorf("halaman channel pengguna tanpa channel:\\n%s", body)
	}

	linkChannel(t, op)
	ch, err := st.ChannelByOwner(context.Background(), operator.ID)
	if err != nil || ch.YouTubeChannelID != "UC123" {
		t.Fatalf("channel pemilik operator = %+v, %v", ch, err)
	}
	// Log mencatat pengguna sendiri.
	entries, _ := st.ListActivity(context.Background(), operator.ID, 50)
	found := false
	for _, entry := range entries {
		if strings.Contains(entry.Message, "ditautkan oleh pengguna sendiri (operator)") {
			found = true
		}
	}
	if !found {
		t.Errorf("log tautkan sendiri tidak ada: %+v", entries)
	}

	// Form terkunci: judul channel tampil, tidak ada select channel.
	_, body = op.do(http.MethodGet, "/tugas/baru", nil)
	if !strings.Contains(body, "Channel Satu") ||
		!strings.Contains(body, "Terkunci ke channel milik akun Anda") ||
		strings.Contains(body, `name="channel_id"`) {
		t.Errorf("form pengguna harus terkunci tanpa pilihan channel:\\n%s", body)
	}
	// channel_id lain dari form ditolak server.
	form := validTaskForm("", 9999, "1VideoOperatorFileIdPanj1")
	resp, body = submitTask(t, op, form)
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "terkunci ke channel milik akun Anda") {
		t.Fatalf("channel_id lain = %d, mau 400 terkunci:\\n%s", resp.StatusCode, body)
	}
	// Tanpa channel_id: masuk ke channel miliknya.
	form = validTaskForm("", 0, "1VideoOperatorFileIdPanj1")
	form.Del("channel_id")
	taskID := mustCreateTask(t, op, form)
	task, _ := st.TaskByID(context.Background(), taskID)
	if task.ChannelID != ch.ID || task.OwnerUserID != operator.ID {
		t.Errorf("tugas pengguna = channel %d owner %d, mau %d/%d",
			task.ChannelID, task.OwnerUserID, ch.ID, operator.ID)
	}

	// Tautkan ulang boleh dimulai (izin analytics), tetapi channel
	// lain tetap ditolak di callback: ikatan tidak bisa diganti.
	setMockChannels(mock, googleapi.Channel{ID: "UC999", Title: "Channel Lain"})
	state2, _ := startLink(t, op, "/channel/tautkan")
	resp, body = callback(t, op, url.Values{"code": {"code-1"}, "state": {state2}})
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "sudah terikat channel lain") {
		t.Errorf("tautkan channel lain = %d, mau 400 sudah terikat:\\n%s", resp.StatusCode, body)
	}
	if ch2, _ := st.ChannelByOwner(context.Background(), operator.ID); ch2.YouTubeChannelID != "UC123" {
		t.Errorf("channel operator berubah jadi %q, mau tetap UC123", ch2.YouTubeChannelID)
	}

	// Channel yang sama ditautkan admin untuk akun lain: ditolak.
	operator2 := createAccount(t, st, "operator2")
	setMockChannels(mock, googleapi.Channel{ID: "UC123", Title: "Channel Satu"})
	state := startLinkFor(t, admin, operator2.ID)
	resp, body = callback(t, admin, url.Values{"code": {"code-1"}, "state": {state}})
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "sudah dimiliki akun AwanPlod lain") {
		t.Errorf("channel sama akun lain = %d, mau 400 dimiliki lain:\\n%s", resp.StatusCode, body)
	}
	if _, err := st.ChannelByOwner(context.Background(), operator2.ID); err == nil {
		t.Error("operator2 tidak boleh mendapat channel milik operator")
	}
}

// Admin menautkan untuk akun tujuan yang benar; manipulasi
// target_user_id di callback diabaikan (tujuan hanya dari state);
// admin menautkan ke akun yang sudah punya channel ditolak; log
// mencatat pelaku + target.
func TestAdminTautkanUntukAkunTujuanDanManipulasiCallback(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	adminUser, err := st.UserByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	operator := createAccount(t, st, "operator")

	state := startLinkFor(t, admin, operator.ID)
	// Manipulasi: callback membawa target admin; harus diabaikan.
	resp, _ := callback(t, admin, url.Values{
		"code": {"code-1"}, "state": {state},
		"target_user_id": {strconv.FormatInt(adminUser.ID, 10)},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback admin untuk operator = %d, mau 303", resp.StatusCode)
	}
	ch, err := st.ChannelByOwner(context.Background(), operator.ID)
	if err != nil || ch.YouTubeChannelID != "UC123" {
		t.Fatalf("channel harus milik operator: %+v, %v", ch, err)
	}
	if _, err := st.ChannelByOwner(context.Background(), adminUser.ID); err == nil {
		t.Error("manipulasi callback memasangkan channel ke admin")
	}
	// Log operator mencatat admin X untuk akun Y.
	op := loginAccount(t, handler, "operator")
	_, body := op.do(http.MethodGet, "/log", nil)
	if !strings.Contains(body, "ditautkan oleh admin admin untuk akun operator") {
		t.Errorf("log operator tidak mencatat pelaku+target:\\n%s", body)
	}
	// Pengguna itu yang melihat tugasnya: buat tugas sebagai operator.
	form := validTaskForm("", 0, "1VideoOperatorFileIdPanj1")
	form.Del("channel_id")
	taskID := mustCreateTask(t, op, form)
	_, body = op.do(http.MethodGet, "/", nil)
	if !strings.Contains(body, "Musik Santai untuk Belajar") {
		t.Errorf("beranda operator tidak memuat tugasnya:\\n%s", body)
	}
	_ = taskID

	// Admin tautkan ulang channel yang sama untuk akun berchannel:
	// boleh (izin analytics), ikatan tetap channel itu.
	state2 := startLinkFor(t, admin, operator.ID)
	resp, body = callback(t, admin, url.Values{"code": {"code-1"}, "state": {state2}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("admin tautkan ulang channel sama = %d, mau 303:\\n%s", resp.StatusCode, body)
	}
	// Pengguna mencoba menautkan untuk akun lain: 403.
	_, body = op.do(http.MethodGet, "/channel", nil)
	resp, _ = op.do(http.MethodPost, "/channel/tautkan", url.Values{
		"csrf_token":     {csrfFrom(t, body)},
		"target_user_id": {strconv.FormatInt(adminUser.ID, 10)},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("pengguna tautkan untuk akun lain = %d, mau 403", resp.StatusCode)
	}
}

// Isolasi antar pengguna di semua endpoint + filter admin per
// akun/channel + log terfilter.
func TestIsolasiPenggunaFilterAdminDanLog(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	op1 := createAccount(t, st, "operator1")
	op2 := createAccount(t, st, "operator2")
	ctx := context.Background()
	ch1, err := st.UpsertChannel(ctx, "UC111", "Channel Satu", "", "v1.token-1", op1.ID)
	if err != nil {
		t.Fatal(err)
	}
	ch2, err := st.UpsertChannel(ctx, "UC222", "Channel Dua", "", "v1.token-2", op2.ID)
	if err != nil {
		t.Fatal(err)
	}
	c1 := loginAccount(t, handler, "operator1")
	c2 := loginAccount(t, handler, "operator2")
	form1 := validTaskForm("", 0, "1VideoSatuFileIdPanjang12")
	form1.Del("channel_id")
	form1.Set("title", "Tugas Operator Satu")
	task1 := mustCreateTask(t, c1, form1)
	form2 := validTaskForm("", 0, "1VideoDuaFileIdPanjang123")
	form2.Del("channel_id")
	form2.Set("title", "Tugas Operator Dua")
	task2 := mustCreateTask(t, c2, form2)

	// Daftar + polling: hanya milik sendiri, parameter filter diabaikan.
	for _, path := range []string{"/", "/api/tugas", "/?akun=" + strconv.FormatInt(op2.ID, 10),
		"/api/tugas?akun=" + strconv.FormatInt(op2.ID, 10)} {
		_, body := c1.do(http.MethodGet, path, nil)
		if !strings.Contains(body, "Tugas Operator Satu") ||
			strings.Contains(body, "Tugas Operator Dua") {
			t.Errorf("isolasi daftar %s bocor:\\n%s", path, body)
		}
	}
	// Detail + batal + jadwal + ulangi tugas orang lain: 404.
	_, detail1 := c1.do(http.MethodGet, fmt.Sprintf("/tugas/%d", task1), nil)
	csrf := csrfFrom(t, detail1)
	resp, _ := c1.do(http.MethodGet, fmt.Sprintf("/tugas/%d", task2), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("detail orang lain = %d, mau 404", resp.StatusCode)
	}
	for _, action := range []string{"batal", "ulangi"} {
		resp, _ = c1.do(http.MethodPost, fmt.Sprintf("/tugas/%d/%s", task2, action),
			url.Values{"csrf_token": {csrf}})
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s tugas orang lain = %d, mau 404", action, resp.StatusCode)
		}
	}
	resp, _ = c1.do(http.MethodPost, fmt.Sprintf("/tugas/%d/jadwal", task2), url.Values{
		"csrf_token": {csrf}, "publish_date": {"2026-12-24"},
		"publish_time": {"09:00"}, "timezone": {"WIB"},
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("edit jadwal orang lain = %d, mau 404", resp.StatusCode)
	}
	task, _ := st.TaskByID(ctx, task2)
	if task.Status != store.TaskQueued {
		t.Errorf("tugas operator2 berubah oleh operator1: %s", task.Status)
	}

	// Log: hanya milik sendiri.
	_, body := c1.do(http.MethodGet, "/log?akun="+strconv.FormatInt(op2.ID, 10), nil)
	if !strings.Contains(body, "Tugas Operator Satu") ||
		strings.Contains(body, "Tugas Operator Dua") {
		t.Errorf("log operator1 bocor:\\n%s", body)
	}

	// Admin filter per akun dan per channel.
	_, body = admin.do(http.MethodGet, "/?akun="+strconv.FormatInt(op1.ID, 10), nil)
	if !strings.Contains(body, "Tugas Operator Satu") ||
		strings.Contains(body, "Tugas Operator Dua") {
		t.Errorf("filter admin per akun salah:\\n%s", body)
	}
	_, body = admin.do(http.MethodGet, "/?channel="+strconv.FormatInt(ch2.ID, 10), nil)
	if strings.Contains(body, "Tugas Operator Satu") ||
		!strings.Contains(body, "Tugas Operator Dua") {
		t.Errorf("filter admin per channel salah:\\n%s", body)
	}
	_, body = admin.do(http.MethodGet, "/api/tugas?akun="+strconv.FormatInt(op2.ID, 10), nil)
	if strings.Contains(body, "Tugas Operator Satu") ||
		!strings.Contains(body, "Tugas Operator Dua") {
		t.Errorf("polling filter admin salah: %s", body)
	}
	_, body = admin.do(http.MethodGet, "/log?akun="+strconv.FormatInt(op1.ID, 10), nil)
	if !strings.Contains(body, "Tugas Operator Satu") ||
		strings.Contains(body, "Tugas Operator Dua") {
		t.Errorf("log filter admin salah:\\n%s", body)
	}
	_ = ch1
}

// Akun dinonaktifkan admin: sesi tercabut, tidak bisa masuk, tugas
// antre ditahan; diaktifkan lagi tugas kembali antre dan bisa masuk.
func TestAkunNonaktifSesiCabutTugasDitahan(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	operator := createAccount(t, st, "operator")
	ctx := context.Background()
	if _, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "", "v1.token", operator.ID); err != nil {
		t.Fatal(err)
	}
	op := loginAccount(t, handler, "operator")
	form := validTaskForm("", 0, "1VideoOperatorFileIdPanj1")
	form.Del("channel_id")
	taskID := mustCreateTask(t, op, form)

	// Admin menonaktifkan dari menu Pengguna.
	_, body := admin.do(http.MethodGet, "/pengguna", nil)
	resp, _ := admin.do(http.MethodPost,
		fmt.Sprintf("/pengguna/%d/nonaktif", operator.ID),
		url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("nonaktifkan = %d, mau 303", resp.StatusCode)
	}
	// Sesi lama tercabut.
	resp, _ = op.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("sesi akun nonaktif = %d ke %q, mau 303 /login", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Tidak bisa masuk, pesan jelas.
	fresh := newClient(t, handler)
	resp = login(t, fresh, "operator", "kata-sandi-operator-123")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login akun nonaktif = %d, mau 401", resp.StatusCode)
	}
	// Tugas ditahan perlu_perhatian.
	task, _ := st.TaskByID(ctx, taskID)
	if task.Status != store.TaskNeedsAttention ||
		!strings.Contains(task.ErrorMessage, "dinonaktifkan") {
		t.Fatalf("tugas akun nonaktif = %+v, mau ditahan", task)
	}
	// Admin pun tidak bisa mengulangi selagi nonaktif.
	_, detail := admin.do(http.MethodGet, fmt.Sprintf("/tugas/%d", taskID), nil)
	resp, _ = admin.do(http.MethodPost, fmt.Sprintf("/tugas/%d/ulangi", taskID),
		url.Values{"csrf_token": {csrfFrom(t, detail)}})
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("ulangi tugas akun nonaktif = %d, mau 409", resp.StatusCode)
	}

	// Aktifkan lagi: tugas kembali antre, bisa masuk.
	_, body = admin.do(http.MethodGet, "/pengguna", nil)
	resp, _ = admin.do(http.MethodPost,
		fmt.Sprintf("/pengguna/%d/aktif", operator.ID),
		url.Values{"csrf_token": {csrfFrom(t, body)}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("aktifkan = %d, mau 303", resp.StatusCode)
	}
	task, _ = st.TaskByID(ctx, taskID)
	if task.Status != store.TaskQueued {
		t.Errorf("tugas sesudah aktif lagi = %s, mau antre", task.Status)
	}
	op2 := loginAccount(t, handler, "operator")
	resp, _ = op2.do(http.MethodGet, "/", nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("beranda sesudah aktif lagi = %d, mau 200", resp.StatusCode)
	}
	// Log mencatat nonaktif/aktif di history operator.
	entries, _ := st.ListActivity(ctx, operator.ID, 50)
	var sawOff, sawOn bool
	for _, entry := range entries {
		sawOff = sawOff || strings.Contains(entry.Message, "dinonaktifkan oleh admin")
		sawOn = sawOn || strings.Contains(entry.Message, "diaktifkan lagi oleh admin")
		if strings.Contains(entry.Message, "kata-sandi") {
			t.Errorf("log memuat kata sandi: %q", entry.Message)
		}
	}
	if !sawOff || !sawOn {
		t.Errorf("log nonaktif/aktif tidak lengkap: %+v", entries)
	}
}

// Minor: channel belum terikat akun ditawari Tautkan Ulang dengan
// pilihan akun tujuan (bukan target_user_id=0 yang ditolak 400), dan
// channel status bermasalah juga ditawari tautkan ulang (admin +
// pemiliknya sendiri).
func TestChannelBelumTerikatDanBermasalahDitawariTautkanUlang(t *testing.T) {
	st, handler, _ := newGoogleTestServer(t, web.Options{Now: func() time.Time { return taskNow }})
	admin := adminClient(t, handler)
	mustSaveCredentials(t, admin)
	ctx := context.Background()
	temp := createAccount(t, st, "temp")
	user2 := createAccount(t, st, "user2")
	bermasalah := createAccount(t, st, "bermasalah")
	legacy, err := st.UpsertChannel(ctx, "UC123", "Channel Legacy", "", "v1.token", temp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOperator(ctx, temp.ID); err != nil {
		t.Fatal(err)
	}
	if legacy, err = st.ChannelByID(ctx, legacy.ID); err != nil || legacy.OwnerUserID != 0 {
		t.Fatalf("channel legacy = %+v, %v; mau belum terikat", legacy, err)
	}
	problem, err := st.UpsertChannel(ctx, "UC456", "Channel Bermasalah", "", "v1.token", bermasalah.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateChannelStatus(ctx, problem.ID, store.StatusProblem, "cek gagal"); err != nil {
		t.Fatal(err)
	}

	resp, body := admin.do(http.MethodGet, "/channel", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /channel admin = %d", resp.StatusCode)
	}
	if strings.Contains(body, `name="target_user_id" value="0"`) {
		t.Errorf("form tautkan ulang channel belum terikat mengirim target 0:\n%s", body)
	}
	if !strings.Contains(body, "Belum terikat akun") ||
		!strings.Contains(body, fmt.Sprintf(`<option value="%d">user2`, user2.ID)) {
		t.Errorf("pilihan pasangkan channel legacy ke user2 tidak ada:\n%s", body)
	}
	if !strings.Contains(body, "Channel Bermasalah") ||
		!strings.Contains(body, fmt.Sprintf(`name="target_user_id" value="%d"`, bermasalah.ID)) {
		t.Errorf("tautkan ulang channel bermasalah untuk pemiliknya tidak ada:\n%s", body)
	}
	if n := strings.Count(body, "Tautkan Ulang"); n < 2 {
		t.Errorf("tombol Tautkan Ulang = %d, mau minimal 2 (legacy + bermasalah):\n%s", n, body)
	}
	// Memilih user2 pada form pasangkan memulai OAuth (303), bukan 400.
	if state := startLinkFor(t, admin, user2.ID); state == "" {
		t.Error("state penautan pasangkan kosong")
	}
	// Pemilik channel bermasalah juga ditawari tautkan ulang sendiri.
	op := loginAccount(t, handler, "bermasalah")
	_, body = op.do(http.MethodGet, "/channel", nil)
	if !strings.Contains(body, "Tautkan Ulang") {
		t.Errorf("halaman channel pemilik bermasalah tanpa Tautkan Ulang:\n%s", body)
	}
}

// Minor: log login gagal menyanitasi newline/karakter kontrol dari
// nama pengguna yang dicoba agar log tetap satu baris.
func TestLogLoginGagalSanitasiUsername(t *testing.T) {
	st, handler := newTestServer(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	c := newClient(t, handler)
	resp := login(t, c, "jahat\nbaris-palsu\r\t\x00suntik", "kata-sandi-salah-123")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("login gagal = %d, mau 401", resp.StatusCode)
	}
	entries, err := st.ListActivity(context.Background(), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		if entry.Action != "login_gagal" {
			continue
		}
		found = true
		if strings.ContainsAny(entry.Message, "\n\r\t\x00") {
			t.Errorf("log login gagal memuat kontrol/newline: %q", entry.Message)
		}
		if !strings.Contains(entry.Message, "jahat baris-palsu") {
			t.Errorf("log login gagal = %q, mau nama tersanitasi satu baris", entry.Message)
		}
	}
	if !found {
		t.Errorf("log login_gagal tidak ada: %+v", entries)
	}
}
