package web

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

// logActivity mencatat satu entri log aktivitas per akun secara
// best-effort: kegagalan mencatat tidak menggagalkan tindakan utama.
// subjectID adalah akun pemilik history; actor adalah pelakunya
// (nil untuk worker/sistem). Pesan bahasa manusia satu baris dan
// tidak boleh memuat secret/token/kata sandi.
func (s *Server) logActivity(ctx context.Context, subjectID int64, actor *store.User, action, message string, taskID, channelID int64) {
	entry := store.ActivityEntry{
		UserID: subjectID, Action: action, Message: message,
		TaskID: taskID, ChannelID: channelID,
	}
	if actor != nil {
		entry.ActorUserID = actor.ID
		entry.ActorLabel = actor.Username
	}
	if err := s.store.LogActivity(ctx, entry); err != nil {
		log.Printf("mencatat log aktivitas %s gagal: %v", action, err)
	}
}

// activityView adalah satu baris log ringkas untuk template:
// [user] [aktivitas] [objek singkat] + jam, detail lengkap di
// balik tombol Detail.
type activityView struct {
	User       string
	Activity   string
	Object     string
	WhenShort  string
	WhenISO    string
	WhenFull   string
	Username   string
	ActorLabel string
	Message    string
	TaskID     int64
}

// labelAktivitas memetakan kode aksi ke frasa singkat baris log.
var labelAktivitas = map[string]string{
	"setup":                 "buat akun admin",
	"login":                 "masuk panel",
	"login_gagal":           "gagal masuk",
	"tugas_dibuat":          "buat tugas",
	"tugas_dibatalkan":      "batalkan tugas",
	"tugas_diulangi":        "ulangi tugas",
	"jadwal_diubah":         "ubah jadwal",
	"akun_dibuat":           "buat akun",
	"sandi_direset":         "reset kata sandi",
	"akun_diaktifkan":       "aktifkan akun",
	"akun_dinonaktifkan":    "nonaktifkan akun",
	"akun_dihapus":          "hapus akun",
	"sandi_diganti":         "ganti kata sandi",
	"kredensial_tersimpan":  "simpan kredensial Google",
	"channel_ditautkan":     "tautkan channel",
	"channel_diputuskan":    "putuskan channel",
	"tugas_selesai":         "upload selesai",
	"tugas_gagal":           "upload gagal",
	"tugas_perlu_perhatian": "upload perlu perhatian",
	"tugas_parkir_kuota":    "upload parkir menunggu reset kuota",
	"playlist_gagal":        "playlist gagal",
	"playlist_selesai":      "masuk playlist",
}

// objekSingkat mengambil objek dari pesan: teks dalam tanda kutip
// pertama (judul tugas/channel), selain itu akun pemilik history.
func objekSingkat(entry store.ActivityEntry) string {
	if i := strings.Index(entry.Message, `"`); i >= 0 {
		if j := strings.Index(entry.Message[i+1:], `"`); j > 0 {
			return entry.Message[i+1 : i+1+j]
		}
	}
	return entry.Username
}

func viewActivity(entry store.ActivityEntry) activityView {
	user := entry.ActorLabel
	if user == "" {
		user = entry.Username
	}
	if user == "" {
		user = "Sistem"
	}
	activity, ok := labelAktivitas[entry.Action]
	if !ok {
		activity = strings.ReplaceAll(entry.Action, "_", " ")
	}
	object := objekSingkat(entry)
	if object == user {
		object = "" // jangan dobel: "50rain masuk panel 50rain"
	}
	wib := entry.CreatedAt.In(time.FixedZone("WIB", 7*60*60))
	return activityView{
		User:       user,
		Activity:   activity,
		Object:     object,
		WhenShort:  wib.Format("2 ") + namaBulanID[int(wib.Month())] + wib.Format(" 15:04") + " WIB",
		WhenISO:    entry.CreatedAt.UTC().Format(time.RFC3339),
		WhenFull:   formatWaktu(entry.CreatedAt),
		Username:   entry.Username,
		ActorLabel: entry.ActorLabel,
		Message:    entry.Message,
		TaskID:     entry.TaskID,
	}
}

// handleActivityLog menampilkan log aktivitas: pengguna hanya log
// akunnya sendiri; admin semua + filter per akun (?akun=ID).
// Penyaringan server-side, parameter akun pengguna biasa diabaikan.
func (s *Server) handleActivityLog(w http.ResponseWriter, r *http.Request, user *store.User) {
	isAdmin := user.Role == store.RoleAdmin
	filterUserID := user.ID
	data := pageData{Title: "Log Aktivitas", User: viewUser(user), Notice: flashNotice(r)}
	if isAdmin {
		filterUserID = 0
		if raw := r.URL.Query().Get("akun"); raw != "" {
			if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
				filterUserID = id
			}
		}
		data.FilterUserID = filterUserID
		users, err := s.store.ListUsers(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, u := range users {
			data.FilterUsers = append(data.FilterUsers, panelUserView{
				ID: u.ID, Username: u.Username,
			})
		}
	}
	entries, err := s.store.ListActivity(r.Context(), filterUserID, 500)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	pageEntries, page, pages := paginate(entries, requestedPage(r, "halaman"))
	data.ActivityPg = pageNav(r, "/log", "halaman", page, pages, len(entries), "")
	for _, entry := range pageEntries {
		data.Activity = append(data.Activity, viewActivity(entry))
	}
	s.render(w, r, http.StatusOK, "log.html", data)
}
