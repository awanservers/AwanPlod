package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/store"
)

// panelUserView adalah tampilan satu akun di menu Pengguna/filter:
// sengaja tanpa PasswordHash, sama seperti userView.
type panelUserView struct {
	ID           int64
	Username     string
	RoleLabel    string
	IsAdmin      bool
	IsSelf       bool
	Active       bool
	ChannelID    int64
	ChannelTitle string
	TaskCount    int
	CreatedAt    string
}

func roleLabel(role string) string {
	if role == store.RoleAdmin {
		return "Admin"
	}
	return "Pengguna"
}

// usersData memuat menu Pengguna: semua akun + channel terikat +
// jumlah tugas per akun.
func (s *Server) usersData(r *http.Request, user *store.User) (pageData, error) {
	data := pageData{Title: "Pengguna", User: viewUser(user), Notice: flashNotice(r)}
	stats, err := s.store.ListUserStats(r.Context())
	if err != nil {
		return data, err
	}
	for _, st := range stats {
		data.AllUsers = append(data.AllUsers, panelUserView{
			ID:           st.User.ID,
			Username:     st.User.Username,
			RoleLabel:    roleLabel(st.User.Role),
			IsAdmin:      st.User.Role == store.RoleAdmin,
			IsSelf:       st.User.ID == user.ID,
			Active:       st.User.Active,
			ChannelID:    st.ChannelID,
			ChannelTitle: st.ChannelTitle,
			TaskCount:    st.TaskCount,
			CreatedAt:    formatWaktu(st.User.CreatedAt),
		})
	}
	pageUsers, page, pages := paginate(data.AllUsers, requestedPage(r, "halaman"))
	data.Users = pageUsers
	data.UsersPage = pageNav(r, "/pengguna", "halaman", page, pages, len(data.AllUsers), "#tab=daftar")
	return data, nil
}

func (s *Server) handleUsers(w http.ResponseWriter, r *http.Request, user *store.User) {
	data, err := s.usersData(r, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "pengguna.html", data)
}

// usersFail merender ulang menu Pengguna dengan pesan galat,
// mempertahankan nama akun baru yang boleh ditampilkan balik.
func (s *Server) usersFail(w http.ResponseWriter, r *http.Request, user *store.User, status int, msg, username string) {
	data, err := s.usersData(r, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data.Error = msg
	data.OperatorUsername = username
	s.render(w, r, status, "pengguna.html", data)
}

// settingsFail merender ulang halaman Pengaturan dengan pesan galat.
func (s *Server) settingsFail(w http.ResponseWriter, r *http.Request, user *store.User, status int, msg, operatorUsername string) {
	data, err := s.settingsData(r, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data.Error = msg
	data.OperatorUsername = operatorUsername
	s.render(w, r, status, "settings.html", data)
}

// validNewPassword memeriksa kata sandi baru + konfirmasinya; pesan
// kosong berarti sah. Aturan sama dengan setup admin pertama.
func validNewPassword(password, confirm string) string {
	if len(password) < minPasswordLen {
		return "Kata sandi minimal 10 karakter."
	}
	if password != confirm {
		return "Konfirmasi kata sandi tidak sama."
	}
	return ""
}

// handleCreateAccount membuat akun baru dari menu Pengguna. Model
// RBAC: satu akun untuk satu channel (mis. satu Muse produksi per
// akun); channel ditautkan pengguna itu sendiri atau dipasangkan
// admin dari halaman Channel.
func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request, user *store.User) {
	username := strings.TrimSpace(r.PostFormValue("username"))
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")
	role := strings.TrimSpace(r.PostFormValue("role"))
	if role == "" {
		role = store.RoleOperator
	}
	if role != store.RoleOperator && role != store.RoleAdmin {
		s.usersFail(w, r, user, http.StatusBadRequest, "Peran akun tidak dikenal.", username)
		return
	}
	if !usernamePattern.MatchString(username) {
		s.usersFail(w, r, user, http.StatusBadRequest,
			"Nama pengguna harus 3–32 karakter: huruf, angka, titik, strip, atau garis bawah.", username)
		return
	}
	if msg := validNewPassword(password, confirm); msg != "" {
		s.usersFail(w, r, user, http.StatusBadRequest, msg, username)
		return
	}
	hash, err := s.hashPassword(password)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	created, err := s.store.CreateUser(r.Context(), username, hash, role)
	if errors.Is(err, store.ErrUsernameTaken) {
		s.usersFail(w, r, user, http.StatusBadRequest,
			"Nama pengguna itu sudah dipakai. Pilih nama lain.", username)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), created.ID, user, "akun_dibuat",
		fmt.Sprintf("Akun %s (%s) dibuat oleh admin %s.", created.Username, roleLabel(role), user.Username), 0, 0)
	redirectFlash(w, r, "/pengguna", "akun-dibuat")
}

// accountTarget memuat akun dari {id} di path menu Pengguna.
func (s *Server) accountTarget(w http.ResponseWriter, r *http.Request, user *store.User) (store.User, bool) {
	id, ok := pathID(r)
	if !ok {
		s.notFound(w, r, user)
		return store.User{}, false
	}
	target, err := s.store.UserByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, user)
		return store.User{}, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return store.User{}, false
	}
	return target, true
}

// handleResetAccountPassword mereset kata sandi akun lain; semua sesi
// akun itu dicabut bersamaan (lihat store.UpdatePassword).
func (s *Server) handleResetAccountPassword(w http.ResponseWriter, r *http.Request, user *store.User) {
	target, ok := s.accountTarget(w, r, user)
	if !ok {
		return
	}
	if target.ID == user.ID {
		s.usersFail(w, r, user, http.StatusBadRequest,
			"Ganti kata sandi sendiri dari halaman Pengaturan.", "")
		return
	}
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")
	if msg := validNewPassword(password, confirm); msg != "" {
		s.usersFail(w, r, user, http.StatusBadRequest, msg, "")
		return
	}
	hash, err := s.hashPassword(password)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.store.UpdatePassword(r.Context(), target.ID, hash); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, user)
			return
		}
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), target.ID, user, "sandi_direset",
		fmt.Sprintf("Kata sandi akun %s direset oleh admin %s; semua sesinya dicabut.", target.Username, user.Username), 0, 0)
	redirectFlash(w, r, "/pengguna", "sandi-direset")
}

// handleSetAccountActive menonaktifkan/mengaktifkan akun. Nonaktif:
// sesi tercabut, tidak bisa masuk, tugas antre ditahan (store +
// worker). Admin tidak bisa menonaktifkan dirinya sendiri.
func (s *Server) handleSetAccountActive(active bool) func(http.ResponseWriter, *http.Request, *store.User) {
	return func(w http.ResponseWriter, r *http.Request, user *store.User) {
		target, ok := s.accountTarget(w, r, user)
		if !ok {
			return
		}
		if !active && target.ID == user.ID {
			s.usersFail(w, r, user, http.StatusBadRequest,
				"Admin tidak bisa menonaktifkan akunnya sendiri.", "")
			return
		}
		if err := s.store.SetUserActive(r.Context(), target.ID, active, s.nowTime()); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				s.notFound(w, r, user)
				return
			}
			s.serverError(w, r, err)
			return
		}
		if active {
			s.logActivity(r.Context(), target.ID, user, "akun_diaktifkan",
				fmt.Sprintf("Akun %s diaktifkan lagi oleh admin %s.", target.Username, user.Username), 0, 0)
			redirectFlash(w, r, "/pengguna", "akun-diaktifkan")
		} else {
			s.logActivity(r.Context(), target.ID, user, "akun_dinonaktifkan",
				fmt.Sprintf("Akun %s dinonaktifkan oleh admin %s; sesi dicabut dan tugas antre ditahan.", target.Username, user.Username), 0, 0)
			redirectFlash(w, r, "/pengguna", "akun-dinonaktifkan")
		}
	}
}

// handleDeleteAccount menghapus akun pengguna (bukan admin). Sesi
// ikut terhapus; channel terikat menjadi belum terikat (admin saja)
// dan riwayat tugas tetap ada.
func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request, user *store.User) {
	target, ok := s.accountTarget(w, r, user)
	if !ok {
		return
	}
	if target.Role == store.RoleAdmin {
		s.notFound(w, r, user)
		return
	}
	if err := s.store.DeleteOperator(r.Context(), target.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, user)
			return
		}
		s.serverError(w, r, err)
		return
	}
	// Subjek log akun yang terhapus menjadi NULL (FK SET NULL);
	// pesan tetap menyebut namanya untuk admin.
	s.logActivity(r.Context(), 0, user, "akun_dihapus",
		fmt.Sprintf("Akun %s dihapus oleh admin %s.", target.Username, user.Username), 0, 0)
	redirectFlash(w, r, "/pengguna", "akun-dihapus")
}

// handleDisconnectAccountChannel memutuskan ikatan channel satu akun
// dari menu Pengguna (reset ikatan): baris channel + token lokal
// dihapus, token dicabut di Google bila tidak dipakai channel lain.
func (s *Server) handleDisconnectAccountChannel(w http.ResponseWriter, r *http.Request, user *store.User) {
	target, ok := s.accountTarget(w, r, user)
	if !ok {
		return
	}
	ch, err := s.store.ChannelByOwner(r.Context(), target.ID)
	if errors.Is(err, store.ErrNotFound) {
		s.usersFail(w, r, user, http.StatusBadRequest,
			"Akun ini belum terikat channel.", "")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.disconnectChannel(r, user, ch); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, user)
			return
		}
		s.serverError(w, r, err)
		return
	}
	redirectFlash(w, r, "/pengguna", "channel-putus")
}

// handleChangeOwnPassword mengganti kata sandi admin yang sedang
// masuk. Semua sesi lama dicabut; sesi ini diterbitkan ulang agar
// admin tidak terlempar keluar.
func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request, user *store.User) {
	current := r.PostFormValue("current_password")
	password := r.PostFormValue("password")
	confirm := r.PostFormValue("password_confirm")
	if !auth.VerifyPassword(user.PasswordHash, current) {
		s.settingsFail(w, r, user, http.StatusBadRequest, "Kata sandi saat ini salah.", "")
		return
	}
	if msg := validNewPassword(password, confirm); msg != "" {
		s.settingsFail(w, r, user, http.StatusBadRequest, msg, "")
		return
	}
	if password == current {
		s.settingsFail(w, r, user, http.StatusBadRequest,
			"Kata sandi baru harus berbeda dari kata sandi saat ini.", "")
		return
	}
	hash, err := s.hashPassword(password)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.store.UpdatePassword(r.Context(), user.ID, hash); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), user.ID, user, "sandi_diganti",
		"Kata sandi sendiri diganti; sesi lama di perangkat lain dicabut.", 0, 0)
	fresh, err := s.store.UserByID(r.Context(), user.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.startSession(w, r, fresh); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirectFlash(w, r, "/pengaturan", "sandi-diganti")
}
