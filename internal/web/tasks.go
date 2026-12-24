package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/store"
)

// Keputusan Task 3 + RBAC 2026-12-22 (docs/known-issues.md):
//   - Satu akun terikat tepat satu channel; history tugas mengikuti
//     pemilik channel (owner_user_id). Pengguna hanya melihat/
//     mengelola tugas akunnya; admin melihat semua + filter per
//     akun/channel. Tugas akun lain dijawab 404, bukan 403, agar
//     keberadaannya tidak bocor. Form pengguna channel-nya terkunci
//     ke channel miliknya; channel_id lain ditolak server.
//   - Membuat tugas ditolak bila channel pilihan tidak terhubung
//     (pilihan form hanya yang terhubung), bukan dibuat lalu ditandai
//     perlu_perhatian. Status perlu_perhatian untuk tautan putus hanya
//     muncul bila channel diputus sesudah tugas dibuat. Kelayakan ini
//     ditegakkan ulang atomik di store, jadi putus tautan yang balapan
//     dengan submit/ulangi dijawab konflik jelas, bukan 500.
//   - File Drive diambil dari link berbagi anyone-with-link (tanpa
//     tautkan akun Drive). Saat tugas dibuat, akses link dicek ringan
//     (Range kecil endpoint publik, timeout wajar): link
//     privat/halaman peringatan ditolak dengan pesan jelas; kegagalan
//     jaringan sementara tidak memblokir pembuatan tugas.
//   - Duplikat (channel + file Drive sama) ditolak selama tugas lama
//     aktif/selesai/perlu_perhatian, termasuk lintas putus/taut ulang
//     channel (snapshot youtube_channel_id migrasi v4); sesudah
//     gagal/dibatalkan file yang sama boleh dibuatkan tugas baru.
//   - Tugas yatim karena channel diputus disambung kembali saat channel
//     yang sama ditautkan ulang; perlu_perhatian yang jadwalnya masih
//     layak langsung kembali antre.
//   - Mengulangi tugas gagal/perlu_perhatian mewajibkan jadwal masih
//     minimal 60 menit lagi, sama seperti membuat/mengedit jadwal;
//     jadwal yang sudah dekat/lewat harus diedit dulu.

const (
	// minLeadTime adalah jarak minimal jadwal tayang dari sekarang
	// saat tugas dibuat, jadwal diedit, atau tugas diulangi. Worker
	// Task 4 punya penjaga kedua (<30 menit ditahan) sebelum upload.
	minLeadTime = store.MinPublishLead
	// Batas atas jadwal yang wajar: YouTube sendiri menolak publishAt
	// yang terlalu jauh; 2 tahun menampung perencanaan konten tahunan
	// tanpa menerima tanggal ketik-salah (mis. tahun 3026).
	maxScheduleYears = 2

	maxTitleRunes       = 100
	maxDescriptionBytes = 5000
	maxTags             = 30
	maxTagRunes         = 100
	// YouTube membatasi total panjang tag 500 karakter: pemisah
	// antar tag dihitung 1, tag ber-spasi dihitung +2 untuk tanda
	// kutip pembungkusnya.
	maxTagsTotalRunes = 500
)

// youtubeCategories adalah kategori YouTube umum yang bisa dipilih saat
// upload (videoCategories.list yang assignable), nama Bahasa Indonesia.
var youtubeCategories = []categoryOption{
	{ID: "1", Name: "Film & Animasi"},
	{ID: "2", Name: "Otomotif & Kendaraan"},
	{ID: "10", Name: "Musik"},
	{ID: "15", Name: "Hewan Peliharaan & Hewan"},
	{ID: "17", Name: "Olahraga"},
	{ID: "19", Name: "Perjalanan & Acara"},
	{ID: "20", Name: "Gaming"},
	{ID: "22", Name: "Orang & Blog"},
	{ID: "23", Name: "Komedi"},
	{ID: "24", Name: "Hiburan"},
	{ID: "25", Name: "Berita & Politik"},
	{ID: "26", Name: "Cara & Gaya"},
	{ID: "27", Name: "Pendidikan"},
	{ID: "28", Name: "Sains & Teknologi"},
	{ID: "29", Name: "Nirlaba & Aktivisme"},
}

func categoryName(id string) string {
	for _, cat := range youtubeCategories {
		if cat.ID == id {
			return cat.Name
		}
	}
	return "Kategori " + id
}

func validCategory(id string) bool {
	for _, cat := range youtubeCategories {
		if cat.ID == id {
			return true
		}
	}
	return false
}

// zonaWaktu memetakan label zona Indonesia ke offset tetapnya
// (Indonesia tidak memakai DST).
var zonaWaktu = map[string]*time.Location{
	"WIB":  time.FixedZone("WIB", 7*60*60),
	"WITA": time.FixedZone("WITA", 8*60*60),
	"WIT":  time.FixedZone("WIT", 9*60*60),
}

// zonaIANAIndonesia memetakan zona IANA Indonesia ke labelnya.
var zonaIANAIndonesia = map[string]string{
	"Asia/Jakarta":   "WIB",
	"Asia/Pontianak": "WIB",
	"Asia/Makassar":  "WITA",
	"Asia/Jayapura":  "WIT",
}

// locationForZone menyelesaikan label WIB/WITA/WIT atau nama zona
// IANA dari browser (mis. Asia/Singapore). Jadwal tetap disimpan UTC;
// zona hanya menentukan cara tanggal+jam input dibaca dan label
// tampil tanpa JS.
func locationForZone(zone string) (loc *time.Location, label string, ok bool) {
	if loc, ok := zonaWaktu[zone]; ok {
		return loc, zone, true
	}
	if zone == "" {
		return nil, "", false
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, "", false
	}
	if label, ok := zonaIANAIndonesia[zone]; ok {
		return loc, label, true
	}
	return loc, zone, true
}

// driveFileIDPattern adalah bentuk ID file Google Drive: huruf, angka,
// strip, garis bawah. ID file asli 28–33 karakter; batas bawah 20
// menolak kata biasa yang ditempel tak sengaja (mis. "bukan-link-drive"
// lolos pada batas 10 dan baru gagal jauh di worker).
var driveFileIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{20,128}$`)

// driveResourceKeyPattern adalah bentuk resource key link berbagi
// Google Drive.
var driveResourceKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// parseDriveLink mengambil ID file + resource key dari link berbagi
// Google Drive segala bentuk umum atau ID polos:
//
//	https://drive.google.com/file/d/ID/view?usp=sharing&resourcekey=RK
//	https://drive.google.com/drive/u/0/file/d/ID/view
//	https://drive.google.com/open?id=ID&resourcekey=RK
//	https://drive.google.com/uc?id=ID&export=download
//	https://drive.google.com/thumbnail?id=ID
//	ID polos
//
// Host selain drive.google.com ditolak (termasuk subdomain peniru dan
// link folder /drive/folders/ID), begitu juga ID/resource key yang
// bentuknya tidak sah. Mengembalikan ID kosong bila tidak valid.
// Resource key disimpan bersama tugas: file tertentu hanya bisa
// diakses lewat link bila resource key-nya ikut dikirim.
func parseDriveLink(raw string) (fileID, resourceKey string) {
	raw = strings.Trim(strings.TrimSpace(raw), `"'`)
	if raw == "" {
		return "", ""
	}
	if driveFileIDPattern.MatchString(raw) {
		return raw, ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return "", ""
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", ""
	}
	if !strings.EqualFold(u.Host, "drive.google.com") {
		return "", ""
	}
	resourceKey = u.Query().Get("resourcekey")
	if resourceKey != "" && !driveResourceKeyPattern.MatchString(resourceKey) {
		return "", ""
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+2 < len(segments); i++ {
		if segments[i] == "file" && segments[i+1] == "d" {
			if id := segments[i+2]; driveFileIDPattern.MatchString(id) {
				return id, resourceKey
			}
			return "", ""
		}
	}
	switch segments[len(segments)-1] {
	case "open", "uc", "thumbnail":
		if id := u.Query().Get("id"); driveFileIDPattern.MatchString(id) {
			return id, resourceKey
		}
	}
	return "", ""
}

// parseTags memecah isian tag koma menjadi daftar bersih: spasi
// dipangkas, kosong dibuang, dobel (tanpa peduli huruf besar/kecil)
// hanya diambil sekali. Error berisi pesan siap tampil.
func parseTags(raw string) ([]string, string) {
	var tags []string
	seen := map[string]bool{}
	total := 0
	for _, part := range strings.Split(raw, ",") {
		tag := strings.TrimSpace(part)
		if tag == "" {
			continue
		}
		if strings.ContainsAny(tag, "<>") {
			return nil, "Tag tidak boleh mengandung karakter < atau >."
		}
		if hasControlRune(tag) {
			return nil, "Tag tidak boleh mengandung baris baru atau karakter kontrol."
		}
		if utf8.RuneCountInString(tag) > maxTagRunes {
			return nil, fmt.Sprintf("Satu tag maksimal %d karakter.", maxTagRunes)
		}
		key := strings.ToLower(tag)
		if seen[key] {
			continue
		}
		seen[key] = true
		// Hitung gaya YouTube: tag ber-spasi dibungkus tanda kutip,
		// jadi totalnya bertambah 2 per tag ber-spasi.
		total += utf8.RuneCountInString(tag)
		if strings.Contains(tag, " ") {
			total += 2
		}
		tags = append(tags, tag)
	}
	if len(tags) > maxTags {
		return nil, fmt.Sprintf("Tag maksimal %d buah.", maxTags)
	}
	// Pemisah antar tag ikut dihitung YouTube, 1 per pemisah.
	if len(tags) > 1 {
		total += len(tags) - 1
	}
	if total > maxTagsTotalRunes {
		return nil, "Total panjang semua tag terlalu panjang untuk YouTube. Kurangi tag."
	}
	if tags == nil {
		tags = []string{}
	}
	return tags, ""
}

// parseSchedule mengubah tanggal + jam + label zona menjadi waktu UTC.
// Error berisi pesan siap tampil; lead time diperiksa pemanggil agar
// pesan "terlalu dekat" bisa dibedakan dari format salah.
func parseSchedule(date, clock, zone string) (time.Time, string) {
	loc, _, ok := locationForZone(zone)
	if !ok {
		return time.Time{}, "Zona waktu tidak dikenal. Pilih WIB, WITA, atau WIT."
	}
	if date == "" || clock == "" {
		return time.Time{}, "Tanggal dan jam tayang wajib diisi."
	}
	parsed, err := time.ParseInLocation("2006-01-02 15:04", date+" "+clock, loc)
	if err != nil {
		// Sebagian browser/automasi mengirim jam dengan detik.
		parsed, err = time.ParseInLocation("2006-01-02 15:04:05", date+" "+clock, loc)
	}
	if err != nil {
		return time.Time{}, "Tanggal/jam tayang tidak valid. Periksa lagi tanggal dan jamnya."
	}
	return parsed.UTC(), ""
}

// hasControlRune melaporkan ada tidaknya karakter kontrol (termasuk
// baris baru dan tab) di dalam teks satu baris seperti judul/tag.
func hasControlRune(text string) bool {
	for _, r := range text {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// scheduleWindowError mengembalikan pesan bila jadwal kurang dari
// minLeadTime dari sekarang atau lebih dari maxScheduleYears ke depan,
// atau "" bila layak.
func scheduleWindowError(publishAt, now time.Time) string {
	if publishAt.Before(now.Add(minLeadTime)) {
		return "Jadwal tayang minimal 60 menit dari sekarang, agar unggahan sempat selesai sebelum tayang."
	}
	if publishAt.After(now.AddDate(maxScheduleYears, 0, 0)) {
		return "Jadwal tayang maksimal 2 tahun dari sekarang. Periksa lagi tanggalnya."
	}
	return ""
}

// --- Tampilan tugas ---

type categoryOption struct {
	ID   string
	Name string
}

type selectOption struct {
	ID    string
	Label string
}

// taskFormView adalah nilai form tugas baru (diisi ulang apa adanya
// sesudah validasi gagal) beserta pilihan channel/Drive/kategori.
type taskFormView struct {
	ChannelID         string
	DriveVideo        string
	DriveThumbnail    string
	Title             string
	Description       string
	Tags              string
	CategoryID        string
	MadeForKids       string // "", "ya", "tidak"
	ContainsSynthetic string
	PublishDate       string
	PublishTime       string
	Timezone          string
	// Playlist: mode "" (tanpa), "existing", atau "new".
	PlaylistMode    string
	PlaylistID      string
	PlaylistNewName string
	PlaylistPrivacy string
	// TimezoneAuto: form segar, JS boleh menyetel zona dari browser.
	TimezoneAuto bool

	Channels   []selectOption
	Categories []categoryOption
	NoChannel  bool
	// LockedChannelTitle terisi untuk pengguna: channel terkunci ke
	// miliknya, tidak ada pilihan channel lain.
	LockedChannelTitle string
	// LockedChannelID untuk mengambil daftar playlist pengguna.
	LockedChannelID string
	// NoChannelMessage menjelaskan kenapa form belum bisa dipakai
	// (belum tautkan channel / channel perlu tautkan ulang).
	NoChannelMessage string
}

// taskView adalah satu baris tugas di dashboard.
type taskView struct {
	ID            int64
	Title         string
	ChannelTitle  string
	Status        string
	StatusLabel   string
	StatusClass   string
	Progress      int
	PublishWIB    string
	PublishAtISO  string
	StudioURL     string
	ErrorMessage  string
	CreatedByName string
}

// taskDetailView adalah halaman detail satu tugas.
type taskDetailView struct {
	taskView
	Description          string
	TagsJoined           string
	CategoryName         string
	MadeForKidsLabel     string
	SyntheticLabel       string
	PlaylistLabel        string
	PlaylistStatusLabel  string
	DriveVideoFileID     string
	DriveThumbnailFileID string
	YouTubeVideoID       string
	PublishLabel         string // dalam zona pilihan pembuat
	CreatedLabel         string
	UpdatedLabel         string
	CanCancel            bool
	CanRetry             bool
	CanEditSchedule      bool
	// Nilai form edit jadwal (diisi ulang sesudah validasi gagal).
	ScheduleDate string
	ScheduleTime string
	ScheduleTZ   string
}

func taskStatusLabel(status string) (label, class string) {
	switch status {
	case store.TaskQueued:
		return "Antre", "badge-warn"
	case store.TaskFetching:
		return "Mengambil dari Drive", "badge-warn"
	case store.TaskUploading:
		return "Mengupload ke YouTube", "badge-warn"
	case store.TaskThumbnail:
		return "Memasang thumbnail", "badge-warn"
	case store.TaskDone:
		return "Selesai, terjadwal", "badge-ok"
	case store.TaskFailed:
		return "Gagal", "badge-danger"
	case store.TaskCancelled:
		return "Dibatalkan", ""
	case store.TaskNeedsAttention:
		return "Perlu perhatian", "badge-danger"
	default:
		return status, ""
	}
}

// formatPublish menampilkan waktu tayang dalam zona berlabel tertentu.
func formatPublish(t time.Time, zone string) string {
	loc, label, ok := locationForZone(zone)
	if !ok {
		loc, label = zonaWaktu["WIB"], "WIB"
	}
	return formatTanggalID(t.In(loc)) + " " + label
}

func viewTask(task store.Task) taskView {
	label, class := taskStatusLabel(task.Status)
	return taskView{
		ID:            task.ID,
		Title:         task.Title,
		ChannelTitle:  task.ChannelTitle,
		Status:        task.Status,
		StatusLabel:   label,
		StatusClass:   class,
		Progress:      task.ProgressPercent,
		PublishWIB:    formatPublish(task.PublishAt, "WIB"),
		PublishAtISO:  task.PublishAt.UTC().Format(time.RFC3339),
		StudioURL:     task.StudioURL,
		ErrorMessage:  task.ErrorMessage,
		CreatedByName: task.CreatedByUsername,
	}
}

func viewTaskDetail(task store.Task) *taskDetailView {
	loc, _, ok := locationForZone(task.Timezone)
	if !ok {
		loc = zonaWaktu["WIB"]
	}
	local := task.PublishAt.In(loc)
	beforeUpload := task.YouTubeVideoID == "" &&
		(task.Status == store.TaskQueued ||
			task.Status == store.TaskNeedsAttention ||
			task.Status == store.TaskFailed)
	// Batal juga boleh selagi worker mengambil/mengupload (video belum
	// ada di YouTube): worker berhenti bersih di batas chunk. Tugas
	// gagal/perlu_perhatian yang videonya sudah tercatat juga boleh
	// dibatalkan (mis. video terhapus di Studio) supaya file yang
	// sama boleh dibuatkan tugas baru; video di YouTube tidak ikut
	// terhapus.
	canCancel := (task.YouTubeVideoID == "" &&
		(beforeUpload ||
			task.Status == store.TaskFetching ||
			task.Status == store.TaskUploading)) ||
		task.Status == store.TaskNeedsAttention ||
		task.Status == store.TaskFailed
	// Tugas gagal/perlu_perhatian yang videonya sudah terupload tetap
	// boleh diubah jadwalnya (tidak bisa dibatalkan, tetapi tidak
	// boleh buntu); worker menyinkronkan jadwal baru ke YouTube.
	canEditSchedule := beforeUpload ||
		task.Status == store.TaskNeedsAttention ||
		task.Status == store.TaskFailed
	detail := &taskDetailView{
		taskView:             viewTask(task),
		Description:          task.Description,
		TagsJoined:           strings.Join(task.Tags, ", "),
		CategoryName:         categoryName(task.CategoryID),
		DriveVideoFileID:     task.DriveVideoFileID,
		DriveThumbnailFileID: task.DriveThumbnailFileID,
		YouTubeVideoID:       task.YouTubeVideoID,
		PublishLabel:         formatPublish(task.PublishAt, task.Timezone),
		CreatedLabel:         formatWaktu(task.CreatedAt),
		UpdatedLabel:         formatWaktu(task.UpdatedAt),
		CanCancel:            canCancel,
		CanEditSchedule:      canEditSchedule,
		CanRetry: task.Status == store.TaskFailed ||
			task.Status == store.TaskNeedsAttention ||
			(task.Status == store.TaskDone && task.PlaylistStatus == "failed"),
		ScheduleDate: local.Format("2006-01-02"),
		ScheduleTime: local.Format("15:04"),
		ScheduleTZ:   task.Timezone,
	}
	if task.PlaylistMode != "" {
		detail.PlaylistLabel = task.PlaylistTitle
		switch task.PlaylistStatus {
		case "done":
			detail.PlaylistStatusLabel = "Sudah masuk playlist"
		case "failed":
			detail.PlaylistStatusLabel = task.PlaylistError
		default:
			detail.PlaylistStatusLabel = "Menunggu upload selesai"
		}
	}
	if task.MadeForKids {
		detail.MadeForKidsLabel = "Ya"
	} else {
		detail.MadeForKidsLabel = "Tidak"
	}
	if task.ContainsSynthetic {
		detail.SyntheticLabel = "Ya"
	} else {
		detail.SyntheticLabel = "Tidak"
	}
	return detail
}

// taskFilter menentukan saringan daftar tugas server-side. Pengguna
// selalu dibatasi history akunnya sendiri (parameter filter diabaikan);
// admin boleh filter per akun (?akun=) dan per channel (?channel=).
func taskFilter(r *http.Request, user *store.User) store.TaskFilter {
	if user.Role != store.RoleAdmin {
		return store.TaskFilter{OwnerUserID: user.ID}
	}
	var filter store.TaskFilter
	if id, err := strconv.ParseInt(r.URL.Query().Get("akun"), 10, 64); err == nil && id > 0 {
		filter.OwnerUserID = id
	}
	if id, err := strconv.ParseInt(r.URL.Query().Get("channel"), 10, 64); err == nil && id > 0 {
		filter.ChannelID = id
	}
	return filter
}

// visibleTask mengambil tugas yang boleh dilihat pengguna. Pengguna
// yang meminta tugas akun lain mendapat ErrNotFound (dijawab 404).
func (s *Server) visibleTask(r *http.Request, user *store.User) (store.Task, error) {
	id, ok := pathID(r)
	if !ok {
		return store.Task{}, store.ErrNotFound
	}
	task, err := s.store.TaskByID(r.Context(), id)
	if err != nil {
		return store.Task{}, err
	}
	if user.Role != store.RoleAdmin && task.OwnerUserID != user.ID {
		return store.Task{}, store.ErrNotFound
	}
	return task, nil
}

// --- Beranda / dashboard ---

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request, user *store.User) {
	filter := taskFilter(r, user)
	tasks, err := s.store.ListTasks(r.Context(), filter)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data := pageData{Title: "Beranda", User: viewUser(user), Notice: flashNotice(r)}
	pageTasks, page, pages := paginate(tasks, requestedPage(r, "halaman"))
	data.TasksPage = pageNav(r, "/", "halaman", page, pages, len(tasks), "")
	for _, task := range pageTasks {
		data.Tasks = append(data.Tasks, viewTask(task))
	}
	if user.Role == store.RoleAdmin {
		data.FilterUserID = filter.OwnerUserID
		data.FilterChannelID = filter.ChannelID
		users, err := s.store.ListUsers(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, u := range users {
			data.FilterUsers = append(data.FilterUsers, panelUserView{ID: u.ID, Username: u.Username})
		}
		channels, err := s.store.ListChannels(r.Context())
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, ch := range channels {
			data.FilterChannels = append(data.FilterChannels, viewChannel(ch))
		}
	} else if ch, err := s.store.ChannelByOwner(r.Context(), user.ID); err == nil {
		view := viewChannel(ch)
		data.OwnChannel = &view
	}
	s.render(w, r, http.StatusOK, "home.html", data)
}

// taskStatusJSON adalah bentuk polling dashboard. Sengaja ramping:
// hanya yang berubah selama worker jalan.
type taskStatusJSON struct {
	ID              int64  `json:"id"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	StatusLabel     string `json:"status_label"`
	StatusClass     string `json:"status_class"`
	ProgressPercent int    `json:"progress_percent"`
	ChannelTitle    string `json:"channel_title"`
	PublishAt       string `json:"publish_at"`
	PublishAtWIB    string `json:"publish_at_wib"`
	StudioURL       string `json:"studio_url"`
	ErrorMessage    string `json:"error_message"`
}

func (s *Server) handleTasksJSON(w http.ResponseWriter, r *http.Request, user *store.User) {
	noStore(w)
	tasks, err := s.store.ListTasks(r.Context(), taskFilter(r, user))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	// Polling mengikuti halaman yang sedang dibuka agar jumlah baris
	// cocok dengan yang dirender (tidak reload berputar).
	pageTasks, _, _ := paginate(tasks, requestedPage(r, "halaman"))
	out := make([]taskStatusJSON, 0, len(pageTasks))
	for _, task := range pageTasks {
		view := viewTask(task)
		out = append(out, taskStatusJSON{
			ID:              task.ID,
			Title:           task.Title,
			Status:          task.Status,
			StatusLabel:     view.StatusLabel,
			StatusClass:     view.StatusClass,
			ProgressPercent: task.ProgressPercent,
			ChannelTitle:    task.ChannelTitle,
			PublishAt:       task.PublishAt.UTC().Format(time.RFC3339),
			PublishAtWIB:    view.PublishWIB,
			StudioURL:       task.StudioURL,
			ErrorMessage:    task.ErrorMessage,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"tasks": out})
}

// --- Form tugas baru ---

// formChannels memuat pilihan channel form tugas sesuai peran:
// admin semua channel terhubung; pengguna hanya channel miliknya
// (terkunci). own adalah channel milik pengguna apa pun statusnya
// (nil bila belum tautkan / untuk admin).
func (s *Server) formChannels(r *http.Request, user *store.User) (connected []store.Channel, own *store.Channel, err error) {
	if user.Role != store.RoleAdmin {
		ch, err := s.store.ChannelByOwner(r.Context(), user.ID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		own = &ch
		if ch.Status == store.StatusConnected {
			connected = []store.Channel{ch}
		}
		return connected, own, nil
	}
	channels, err := s.store.ListChannels(r.Context())
	if err != nil {
		return nil, nil, err
	}
	for _, ch := range channels {
		if ch.Status == store.StatusConnected {
			connected = append(connected, ch)
		}
	}
	return connected, nil, nil
}

func newTaskForm(user *store.User, channels []store.Channel, own *store.Channel) *taskFormView {
	form := &taskFormView{
		Timezone:        "WIB",
		PlaylistPrivacy: "public",
		TimezoneAuto:    true,
		Categories:      youtubeCategories,
		NoChannel:       len(channels) == 0,
	}
	for _, ch := range channels {
		form.Channels = append(form.Channels, selectOption{
			ID: strconv.FormatInt(ch.ID, 10), Label: ch.Title,
		})
	}
	if len(channels) == 1 {
		form.ChannelID = strconv.FormatInt(channels[0].ID, 10)
	}
	if user.Role != store.RoleAdmin {
		switch {
		case own == nil:
			form.NoChannelMessage = "Akun Anda belum terikat channel YouTube. Tautkan channel Anda dulu di halaman Channel, baru buat tugas."
		case own.Status != store.StatusConnected:
			form.NoChannelMessage = "Channel Anda (" + own.Title + ") sedang tidak terhubung. Tautkan ulang di halaman Channel, baru buat tugas."
		default:
			form.LockedChannelTitle = own.Title
			form.LockedChannelID = strconv.FormatInt(own.ID, 10)
		}
	} else if len(channels) == 0 {
		form.NoChannelMessage = "Belum ada channel YouTube yang terhubung. Tautkan channel dulu di halaman Channel sebelum tugas bisa dibuat."
	}
	return form
}

func (s *Server) handleNewTaskForm(w http.ResponseWriter, r *http.Request, user *store.User) {
	channels, own, err := s.formChannels(r, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "task_new.html", pageData{
		Title: "Tugas Baru", User: viewUser(user),
		Form: newTaskForm(user, channels, own),
	})
}

// chosenChannel mengembalikan channel tujuan terpilih yang sah untuk
// pengguna ini, atau nil bila belum/tidak sah.
func chosenChannel(user *store.User, channels []store.Channel, own *store.Channel, channelID string) *store.Channel {
	if user.Role != store.RoleAdmin {
		if own != nil && own.Status == store.StatusConnected {
			return own
		}
		return nil
	}
	for i := range channels {
		if strconv.FormatInt(channels[i].ID, 10) == channelID {
			return &channels[i]
		}
	}
	return nil
}

// validateTaskForm memvalidasi semua isian form tugas di server dan
// mengembalikan masukan siap simpan + error per field (kunci = nama
// field form). Nilai form dipertahankan apa adanya di formView.
func (s *Server) validateTaskForm(r *http.Request, user *store.User, channels []store.Channel, own *store.Channel) (store.NewTask, *taskFormView, map[string]string) {
	form := newTaskForm(user, channels, own)
	form.ChannelID = strings.TrimSpace(r.PostFormValue("channel_id"))
	form.DriveVideo = strings.TrimSpace(r.PostFormValue("drive_video"))
	form.DriveThumbnail = strings.TrimSpace(r.PostFormValue("drive_thumbnail"))
	form.Title = strings.TrimSpace(r.PostFormValue("title"))
	form.Description = r.PostFormValue("description")
	form.Tags = r.PostFormValue("tags")
	form.CategoryID = strings.TrimSpace(r.PostFormValue("category_id"))
	form.MadeForKids = strings.TrimSpace(r.PostFormValue("made_for_kids"))
	form.ContainsSynthetic = strings.TrimSpace(r.PostFormValue("contains_synthetic"))
	form.PublishDate = strings.TrimSpace(r.PostFormValue("publish_date"))
	form.PublishTime = strings.TrimSpace(r.PostFormValue("publish_time"))
	form.Timezone = strings.TrimSpace(r.PostFormValue("timezone"))
	form.PlaylistMode = strings.TrimSpace(r.PostFormValue("playlist_mode"))
	form.PlaylistID = strings.TrimSpace(r.PostFormValue("playlist_id"))
	form.PlaylistNewName = strings.TrimSpace(r.PostFormValue("playlist_new_name"))
	form.PlaylistPrivacy = strings.TrimSpace(r.PostFormValue("playlist_privacy"))
	if form.PlaylistPrivacy == "" {
		form.PlaylistPrivacy = "public"
	}
	if form.Timezone == "" {
		form.Timezone = "WIB"
	}

	errs := map[string]string{}
	in := store.NewTask{CreatedBy: user.ID, Timezone: form.Timezone}

	// Channel: hanya yang terhubung yang diterima. Pengguna terkunci
	// ke channel miliknya: channel_id lain dari form ditolak server,
	// kosong berarti channel miliknya.
	if user.Role != store.RoleAdmin {
		switch {
		case own == nil:
			errs["channel_id"] = "Akun Anda belum terikat channel YouTube. Tautkan channel Anda dulu di halaman Channel, baru buat tugas."
		case own.Status != store.StatusConnected:
			errs["channel_id"] = "Channel Anda sedang tidak terhubung. Tautkan ulang di halaman Channel, baru buat tugas."
		case form.ChannelID != "" && form.ChannelID != strconv.FormatInt(own.ID, 10):
			errs["channel_id"] = "Channel tugas terkunci ke channel milik akun Anda (" + own.Title + ")."
		default:
			in.ChannelID = own.ID
			form.ChannelID = strconv.FormatInt(own.ID, 10)
		}
	} else if len(channels) == 0 {
		errs["channel_id"] = "Belum ada channel YouTube yang terhubung. Tautkan channel dulu di halaman Channel sebelum tugas bisa dibuat."
	} else {
		found := false
		for _, ch := range channels {
			if strconv.FormatInt(ch.ID, 10) == form.ChannelID {
				in.ChannelID = ch.ID
				found = true
			}
		}
		if !found {
			errs["channel_id"] = "Pilih channel YouTube yang terhubung."
		}
	}

	in.DriveVideoFileID, in.DriveVideoResourceKey = parseDriveLink(form.DriveVideo)
	if form.DriveVideo == "" {
		errs["drive_video"] = "Link Google Drive video wajib diisi."
	} else if in.DriveVideoFileID == "" {
		errs["drive_video"] = "Link video tidak dikenali. Tempel link berbagi Google Drive (drive.google.com/file/d/...) atau ID file-nya."
	}
	if form.DriveThumbnail != "" {
		in.DriveThumbnailFileID, in.DriveThumbnailResourceKey = parseDriveLink(form.DriveThumbnail)
		if in.DriveThumbnailFileID == "" {
			errs["drive_thumbnail"] = "Link thumbnail tidak dikenali. Tempel link berbagi Google Drive atau ID file-nya, atau kosongkan."
		} else if in.DriveThumbnailFileID == in.DriveVideoFileID && in.DriveVideoFileID != "" {
			errs["drive_thumbnail"] = "Thumbnail tidak boleh file yang sama dengan video."
		}
	}

	in.Title = form.Title
	switch {
	case form.Title == "":
		errs["title"] = "Judul wajib diisi."
	case utf8.RuneCountInString(form.Title) > maxTitleRunes:
		errs["title"] = fmt.Sprintf("Judul maksimal %d karakter.", maxTitleRunes)
	case strings.ContainsAny(form.Title, "<>"):
		errs["title"] = "Judul tidak boleh mengandung karakter < atau >."
	case hasControlRune(form.Title):
		errs["title"] = "Judul tidak boleh mengandung baris baru atau karakter kontrol."
	}

	in.Description = form.Description
	switch {
	case len(form.Description) > maxDescriptionBytes:
		errs["description"] = fmt.Sprintf("Deskripsi maksimal %d byte.", maxDescriptionBytes)
	case strings.ContainsAny(form.Description, "<>"):
		errs["description"] = "Deskripsi tidak boleh mengandung karakter < atau >."
	}

	tags, tagErr := parseTags(form.Tags)
	if tagErr != "" {
		errs["tags"] = tagErr
	}
	in.Tags = tags

	in.CategoryID = form.CategoryID
	if !validCategory(form.CategoryID) {
		errs["category_id"] = "Pilih kategori video."
	}

	switch form.MadeForKids {
	case "ya":
		in.MadeForKids = true
	case "tidak":
		in.MadeForKids = false
	default:
		errs["made_for_kids"] = "Pilih deklarasi made for kids: ya atau tidak."
	}
	switch form.ContainsSynthetic {
	case "ya":
		in.ContainsSynthetic = true
	case "tidak":
		in.ContainsSynthetic = false
	default:
		errs["contains_synthetic"] = "Pilih deklarasi konten sintetis/AI: ya atau tidak."
	}

	// Playlist opsional: tanpa, yang sudah ada (diverifikasi milik
	// channel tujuan lewat daftar YouTube channel itu), atau baru.
	switch form.PlaylistMode {
	case "":
		// Tanpa playlist.
	case "existing":
		if form.PlaylistID == "" {
			errs["playlist"] = "Pilih playlist yang sudah ada, atau pilih Tanpa playlist."
		} else if chosen := chosenChannel(user, channels, own, form.ChannelID); chosen == nil {
			errs["playlist"] = "Pilih channel tujuan dulu sebelum memilih playlist."
		} else if playlists, err := s.channelPlaylists(r.Context(), *chosen); err != nil {
			errs["playlist"] = "Daftar playlist channel ini tidak bisa diverifikasi dari YouTube. Pilih Tanpa playlist atau Buat playlist baru, atau coba lagi nanti."
		} else {
			found := false
			for _, pl := range playlists {
				if pl.ID == form.PlaylistID {
					found = true
					in.PlaylistMode = "existing"
					in.PlaylistID = pl.ID
					in.PlaylistTitle = pl.Title
				}
			}
			if !found {
				errs["playlist"] = "Playlist pilihan tidak ada di channel tujuan. Muat ulang daftar playlist lalu pilih lagi."
			}
		}
	case "new":
		switch {
		case form.PlaylistNewName == "":
			errs["playlist"] = "Nama playlist baru wajib diisi."
		case utf8.RuneCountInString(form.PlaylistNewName) > 150:
			errs["playlist"] = "Nama playlist maksimal 150 karakter."
		case strings.ContainsAny(form.PlaylistNewName, "<>"):
			errs["playlist"] = "Nama playlist tidak boleh mengandung karakter < atau >."
		case form.PlaylistPrivacy != "public" && form.PlaylistPrivacy != "unlisted" && form.PlaylistPrivacy != "private":
			errs["playlist"] = "Pilih visibilitas playlist: public, unlisted, atau private."
		default:
			in.PlaylistMode = "new"
			in.PlaylistTitle = form.PlaylistNewName
			in.PlaylistPrivacy = form.PlaylistPrivacy
		}
	default:
		errs["playlist"] = "Pilihan playlist tidak dikenal."
	}

	publishAt, scheduleErr := parseSchedule(form.PublishDate, form.PublishTime, form.Timezone)
	if scheduleErr != "" {
		errs["jadwal"] = scheduleErr
	} else if leadErr := scheduleWindowError(publishAt, s.nowTime()); leadErr != "" {
		errs["jadwal"] = leadErr
	} else {
		in.PublishAt = publishAt
	}

	return in, form, errs
}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request, user *store.User) {
	channels, own, err := s.formChannels(r, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	in, form, errs := s.validateTaskForm(r, user, channels, own)
	renderForm := func(status int) {
		s.render(w, r, status, "task_new.html", pageData{
			Title: "Tugas Baru", User: viewUser(user),
			Form: form, FieldErrors: errs,
			Error: "Periksa lagi isian yang ditandai di bawah.",
		})
	}
	if len(errs) > 0 {
		renderForm(http.StatusBadRequest)
		return
	}
	// Cek akses link berbagi ringan sebelum tugas disimpan: link
	// privat/halaman peringatan ditolak sekarang dengan pesan jelas,
	// bukan gagal jauh di worker. Kegagalan jaringan sementara tidak
	// memblokir (worker mencoba lagi saat giliran upload).
	if field, msg := s.probeDriveLinks(r, in); msg != "" {
		errs[field] = msg
		renderForm(http.StatusBadRequest)
		return
	}
	task, err := s.store.CreateTask(r.Context(), in)
	if errors.Is(err, store.ErrLinkNotConnected) {
		// Tautan diputus di antara form dimuat dan disubmit.
		errs["channel_id"] = "Channel pilihan sudah tidak terhubung. Muat ulang halaman ini dan periksa pilihan channel."
		s.render(w, r, http.StatusConflict, "task_new.html", pageData{
			Title: "Tugas Baru", User: viewUser(user),
			Form: form, FieldErrors: errs,
			Error: "Tautan berubah selagi form diisi. Periksa lagi isian yang ditandai di bawah.",
		})
		return
	}
	if errors.Is(err, store.ErrDuplicateTask) {
		errs["drive_video"] = "File video ini sudah punya tugas aktif atau selesai di channel tersebut. Periksa daftar tugas di Beranda; tugas yang gagal/dibatalkan boleh dibuat ulang."
		renderForm(http.StatusBadRequest)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), task.OwnerUserID, user, "tugas_dibuat",
		fmt.Sprintf("Tugas %q dibuat untuk channel %q, tayang %s.", task.Title, task.ChannelTitle, formatPublish(task.PublishAt, task.Timezone)),
		task.ID, task.ChannelID)
	redirectFlash(w, r, fmt.Sprintf("/tugas/%d", task.ID), "tugas-dibuat")
}

// probeDriveLinks memeriksa akses link video (+ thumbnail bila ada)
// tanpa mengunduh penuh. Mengembalikan (field, pesan) hanya untuk
// penolakan definitif (link privat/halaman peringatan/file tidak
// ada); error sementara (jaringan, 5xx, kuota sesaat) menghasilkan
// pesan kosong agar pembuatan tugas tidak menggantung/gagal karena
// gangguan sesaat — worker yang akan menghadapinya saat upload.
// Timeout total dibatasi agar form tidak menggantung lama.
func (s *Server) probeDriveLinks(r *http.Request, in store.NewTask) (string, string) {
	drive := s.google.NewShareDownloader()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	probe := func(ref googleapi.ShareRef) string {
		probeCtx, probeCancel := context.WithTimeout(ctx, 12*time.Second)
		defer probeCancel()
		if _, err := drive.Probe(probeCtx, ref); err != nil {
			if googleapi.IsLinkInaccessible(err) || googleapi.IsNotFound(err) {
				return err.Error()
			}
		}
		return ""
	}
	if msg := probe(googleapi.ShareRef{ID: in.DriveVideoFileID, ResourceKey: in.DriveVideoResourceKey}); msg != "" {
		return "drive_video", msg
	}
	if in.DriveThumbnailFileID != "" {
		if msg := probe(googleapi.ShareRef{ID: in.DriveThumbnailFileID, ResourceKey: in.DriveThumbnailResourceKey}); msg != "" {
			return "drive_thumbnail", msg
		}
	}
	return "", ""
}

// --- Detail + tindakan tugas ---

func (s *Server) renderTaskDetail(w http.ResponseWriter, r *http.Request, user *store.User, task store.Task, status int, errMsg string, fieldErrs map[string]string) {
	s.render(w, r, status, "task_detail.html", pageData{
		Title: "Detail Tugas", User: viewUser(user),
		Notice: flashNotice(r), Error: errMsg,
		Task: viewTaskDetail(task), FieldErrors: fieldErrs,
	})
}

func (s *Server) handleTaskDetail(w http.ResponseWriter, r *http.Request, user *store.User) {
	task, err := s.visibleTask(r, user)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, user)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderTaskDetail(w, r, user, task, http.StatusOK, "", nil)
}

// taskAction memuat tugas yang terlihat pengguna untuk handler POST
// tindakan; mengembalikan false bila respons galat sudah ditulis.
func (s *Server) taskAction(w http.ResponseWriter, r *http.Request, user *store.User) (store.Task, bool) {
	task, err := s.visibleTask(r, user)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, user)
		return store.Task{}, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return store.Task{}, false
	}
	return task, true
}

func (s *Server) handleCancelTask(w http.ResponseWriter, r *http.Request, user *store.User) {
	task, ok := s.taskAction(w, r, user)
	if !ok {
		return
	}
	err := s.store.CancelTask(r.Context(), task.ID)
	if errors.Is(err, store.ErrTaskState) {
		s.renderTaskDetail(w, r, user, task, http.StatusConflict,
			"Tugas ini sudah diproses atau selesai, jadi tidak bisa dibatalkan dari panel.", nil)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), task.OwnerUserID, user, "tugas_dibatalkan",
		fmt.Sprintf("Tugas %q dibatalkan oleh %s.", task.Title, user.Username), task.ID, task.ChannelID)
	redirectFlash(w, r, fmt.Sprintf("/tugas/%d", task.ID), "tugas-dibatalkan")
}

func (s *Server) handleRetryTask(w http.ResponseWriter, r *http.Request, user *store.User) {
	task, ok := s.taskAction(w, r, user)
	if !ok {
		return
	}
	conflict := func(msg string) {
		s.renderTaskDetail(w, r, user, task, http.StatusConflict, msg, nil)
	}
	playlistRetry := task.Status == store.TaskDone && task.PlaylistStatus == "failed"
	if task.Status != store.TaskFailed && task.Status != store.TaskNeedsAttention && !playlistRetry {
		conflict("Hanya tugas gagal, perlu perhatian, atau yang playlist-nya gagal yang bisa diulangi.")
		return
	}
	if task.ChannelID == 0 {
		conflict("Channel tugas ini sudah diputuskan. Tautkan ulang channel yang sama dari halaman Channel; tugas ini akan tersambung kembali dan bisa diulangi.")
		return
	}
	channel, err := s.store.ChannelByID(r.Context(), task.ChannelID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, r, err)
		return
	}
	if err != nil || channel.Status != store.StatusConnected {
		conflict("Channel tugas ini sedang tidak terhubung. Periksa atau tautkan ulang channel dari halaman Channel, lalu ulangi.")
		return
	}
	if !playlistRetry {
		if leadErr := scheduleWindowError(task.PublishAt, s.nowTime()); leadErr != "" {
			conflict("Jadwal tayang tugas ini sudah lewat, kurang dari 60 menit lagi, atau terlalu jauh. Edit jadwal dulu, lalu ulangi.")
			return
		}
	}
	err = s.store.RetryTask(r.Context(), task.ID, s.nowTime().Add(minLeadTime))
	if errors.Is(err, store.ErrDuplicateTask) {
		conflict("File video ini sudah punya tugas aktif lain di channel tersebut, jadi tugas ini tidak bisa diantrekan lagi.")
		return
	}
	if errors.Is(err, store.ErrTaskNotEligible) || errors.Is(err, store.ErrLinkNotConnected) {
		// Tautan/jadwal berubah di antara pemeriksaan dan penulisan.
		conflict("Channel atau jadwal tugas ini baru saja berubah sehingga belum layak diulangi. Muat ulang halaman ini dan periksa lagi.")
		return
	}
	if errors.Is(err, store.ErrTaskState) {
		conflict("Status tugas sudah berubah. Muat ulang halaman ini.")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), task.OwnerUserID, user, "tugas_diulangi",
		fmt.Sprintf("Tugas %q diulangi oleh %s, kembali antre.", task.Title, user.Username), task.ID, task.ChannelID)
	redirectFlash(w, r, fmt.Sprintf("/tugas/%d", task.ID), "tugas-diulangi")
}

func (s *Server) handleEditTaskSchedule(w http.ResponseWriter, r *http.Request, user *store.User) {
	task, ok := s.taskAction(w, r, user)
	if !ok {
		return
	}
	date := strings.TrimSpace(r.PostFormValue("publish_date"))
	clock := strings.TrimSpace(r.PostFormValue("publish_time"))
	zone := strings.TrimSpace(r.PostFormValue("timezone"))
	if zone == "" {
		zone = "WIB"
	}
	fail := func(status int, msg string) {
		// Nilai yang baru diketik dipertahankan di form edit jadwal.
		detail := viewTaskDetail(task)
		detail.ScheduleDate = date
		detail.ScheduleTime = clock
		detail.ScheduleTZ = zone
		s.render(w, r, status, "task_detail.html", pageData{
			Title: "Detail Tugas", User: viewUser(user),
			Task: detail, FieldErrors: map[string]string{"jadwal": msg},
		})
	}
	publishAt, scheduleErr := parseSchedule(date, clock, zone)
	if scheduleErr != "" {
		fail(http.StatusBadRequest, scheduleErr)
		return
	}
	if leadErr := scheduleWindowError(publishAt, s.nowTime()); leadErr != "" {
		fail(http.StatusBadRequest, leadErr)
		return
	}
	err := s.store.UpdateTaskSchedule(r.Context(), task.ID, publishAt, zone)
	if errors.Is(err, store.ErrTaskState) {
		s.renderTaskDetail(w, r, user, task, http.StatusConflict,
			"Tugas ini sudah diproses atau selesai, jadi jadwalnya tidak bisa diubah dari panel. Ubah jadwal di YouTube Studio bila video sudah terupload.", nil)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.logActivity(r.Context(), task.OwnerUserID, user, "jadwal_diubah",
		fmt.Sprintf("Jadwal tugas %q diubah oleh %s menjadi %s.", task.Title, user.Username, formatPublish(publishAt, zone)), task.ID, task.ChannelID)
	redirectFlash(w, r, fmt.Sprintf("/tugas/%d", task.ID), "jadwal-diubah")
}
