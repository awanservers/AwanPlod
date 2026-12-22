package web_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

func seedPlaylistChannel(t *testing.T, st *store.Store, ownerID int64, ytID, title string) int64 {
	t.Helper()
	box := secretbox.New([]byte(testSecret))
	enc, err := box.Encrypt(secretbox.ContextChannelRefreshToken, testRefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := st.UpsertChannel(context.Background(), ytID, title, "", enc, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	return ch.ID
}

func TestPlaylistDaftarPilihAdaBaruDanManipulasi(t *testing.T) {
	st, handler, mock := newTaskTestServerMock(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	mustSaveCredentials(t, admin)
	adminUser, _ := st.UserByUsername(context.Background(), "admin")
	channelID := seedPlaylistChannel(t, st, adminUser.ID, "UC123", "Channel Musik")
	mock.mu.Lock()
	mock.playlists = []googleapi.Playlist{
		{ID: "PLsantai", Title: "Musik Santai", Privacy: "public"},
		{ID: "PLfokus", Title: "Fokus", Privacy: "private"},
	}
	mock.mu.Unlock()

	// Daftar playlist channel tujuan.
	resp, body := admin.do(http.MethodGet, fmt.Sprintf("/api/channel/%d/playlists", channelID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "PLsantai") ||
		!strings.Contains(body, "Musik Santai") {
		t.Fatalf("daftar playlist = %d: %s", resp.StatusCode, body)
	}
	// Form memuat field playlist.
	_, body = admin.do(http.MethodGet, "/tugas/baru", nil)
	for _, want := range []string{"Playlist (opsional)", "Tanpa playlist",
		"Playlist yang sudah ada", "Buat playlist baru", "Visibilitas playlist"} {
		if !strings.Contains(body, want) {
			t.Errorf("form tidak memuat %q", want)
		}
	}
	// Pilih yang sudah ada: tersimpan + snapshot judul.
	form := validTaskForm("", channelID, "1VideoFileIdPanjang123456")
	form.Set("playlist_mode", "existing")
	form.Set("playlist_id", "PLsantai")
	id := mustCreateTask(t, admin, form)
	task, _ := st.TaskByID(context.Background(), id)
	if task.PlaylistMode != "existing" || task.PlaylistID != "PLsantai" ||
		task.PlaylistTitle != "Musik Santai" || task.PlaylistStatus != "pending" {
		t.Errorf("tugas playlist existing = %+v", task)
	}
	// Manipulasi playlist_id yang bukan milik channel ditolak.
	form = validTaskForm("", channelID, "2VideoFileIdPanjang123456")
	form.Set("playlist_mode", "existing")
	form.Set("playlist_id", "PLchannelLain")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "tidak ada di channel tujuan") {
		t.Errorf("playlist manipulasi = %d: %s", resp.StatusCode, body)
	}
	// Buat baru: nama kosong dan >150 ditolak, yang sah tersimpan.
	form = validTaskForm("", channelID, "3VideoFileIdPanjang123456")
	form.Set("playlist_mode", "new")
	form.Set("playlist_new_name", "")
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "Nama playlist baru wajib diisi") {
		t.Errorf("nama playlist kosong = %d", resp.StatusCode)
	}
	form.Set("playlist_new_name", strings.Repeat("a", 151))
	resp, body = submitTask(t, admin, form)
	if resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "maksimal 150 karakter") {
		t.Errorf("nama playlist 151 = %d", resp.StatusCode)
	}
	form.Set("playlist_new_name", strings.Repeat("a", 150))
	form.Set("playlist_privacy", "unlisted")
	id = mustCreateTask(t, admin, form)
	task, _ = st.TaskByID(context.Background(), id)
	if task.PlaylistMode != "new" || task.PlaylistPrivacy != "unlisted" ||
		len([]rune(task.PlaylistTitle)) != 150 || task.PlaylistStatus != "pending" {
		t.Errorf("tugas playlist baru = %+v", task)
	}
	// Daftar gagal diambil: endpoint pesan jelas, tugas tanpa
	// playlist tetap bisa dibuat.
	mock.mu.Lock()
	mock.playlistsFail = true
	mock.mu.Unlock()
	resp, body = admin.do(http.MethodGet, fmt.Sprintf("/api/channel/%d/playlists", channelID), nil)
	if resp.StatusCode != http.StatusBadGateway ||
		!strings.Contains(body, "tetap bisa dibuat tanpa playlist") {
		t.Errorf("daftar playlist gagal = %d: %s", resp.StatusCode, body)
	}
	form = validTaskForm("", channelID, "4VideoFileIdPanjang123456")
	mustCreateTask(t, admin, form)
}

func TestPlaylistIsolasiPengguna(t *testing.T) {
	st, handler, mock := newTaskTestServerMock(t)
	admin := newClient(t, handler)
	setupAdmin(t, admin)
	mustSaveCredentials(t, admin)
	adminUser, _ := st.UserByUsername(context.Background(), "admin")
	channelAdmin := seedPlaylistChannel(t, st, adminUser.ID, "UCadmin", "Channel Admin")
	operator := createAccount(t, st, "operator")
	channelOp := seedPlaylistChannel(t, st, operator.ID, "UCop", "Channel Operator")
	mock.mu.Lock()
	mock.playlists = []googleapi.Playlist{{ID: "PLop", Title: "Playlist Operator", Privacy: "public"}}
	mock.mu.Unlock()
	op := loginAccount(t, handler, "operator")

	// Channel admin tidak terlihat pengguna.
	resp, _ := op.do(http.MethodGet, fmt.Sprintf("/api/channel/%d/playlists", channelAdmin), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("playlist channel orang lain = %d, mau 404", resp.StatusCode)
	}
	// Channel sendiri bisa.
	resp, body := op.do(http.MethodGet, fmt.Sprintf("/api/channel/%d/playlists", channelOp), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "PLop") {
		t.Errorf("playlist channel sendiri = %d: %s", resp.StatusCode, body)
	}
}
