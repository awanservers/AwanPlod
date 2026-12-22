package web

import (
	"context"
	"log"
	"net/http"
	"strconv"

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

// activityView adalah satu baris log untuk template.
type activityView struct {
	When       string
	Username   string
	ActorLabel string
	Message    string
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
		data.Activity = append(data.Activity, activityView{
			When:       formatWaktu(entry.CreatedAt),
			Username:   entry.Username,
			ActorLabel: entry.ActorLabel,
			Message:    entry.Message,
		})
	}
	s.render(w, r, http.StatusOK, "log.html", data)
}
