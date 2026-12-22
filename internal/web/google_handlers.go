package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/awanservers/AwanPlod/internal/auth"
	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/googleauth"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

// oauthCallbackPath adalah satu-satunya Redirect URI yang didaftarkan
// ke Google Cloud untuk penautan channel. File Drive tidak ditautkan:
// diambil dari link berbagi anyone-with-link.
const oauthCallbackPath = "/oauth/callback"

// oauthStateTTL membatasi umur state penautan.
const oauthStateTTL = 10 * time.Minute

// flashMessages memetakan kode flash di query (?flash=...) ke teks tetap.
// Teks bebas dari URL tidak pernah ditampilkan, jadi tautan kiriman
// orang lain tidak bisa menanam pesan palsu di panel.
var flashMessages = map[string]string{
	"kredensial-tersimpan":      "Kredensial OAuth Google tersimpan.",
	"kredensial-json-tersimpan": "Kredensial OAuth Google tersimpan dari file JSON.",
	"kredensial-json-redirect":  "Kredensial OAuth Google tersimpan dari file JSON, tetapi ada peringatan Redirect URI di tab Kredensial OAuth.",
	"channel-terhubung":         "Channel YouTube berhasil ditautkan.",
	"channel-putus":             "Channel diputuskan. Token lokalnya sudah dihapus.",
	"cek-selesai":               "Pemeriksaan koneksi selesai. Lihat status terbaru di daftar.",
	"kredensial-belum":          "Isi dulu Client ID/Secret Google di Pengaturan sebelum menautkan channel.",
	"tugas-dibuat":              "Tugas dibuat dan masuk antrean. Video akan diupload sebagai private lalu tayang otomatis sesuai jadwal.",
	"tugas-dibatalkan":          "Tugas dibatalkan.",
	"tugas-diulangi":            "Tugas kembali masuk antrean.",
	"jadwal-diubah":             "Jadwal tayang diubah.",
	"akun-dibuat":               "Akun dibuat. Pengguna bisa masuk, menautkan channel-nya, dan membuat tugas untuk channel itu.",
	"akun-dihapus":              "Akun dihapus. Riwayat tugasnya tetap tersimpan; channel-nya menjadi belum terikat (admin saja).",
	"sandi-direset":             "Kata sandi akun direset. Semua sesi akun itu sudah dicabut.",
	"akun-dinonaktifkan":        "Akun dinonaktifkan. Sesinya dicabut dan tugas antre miliknya ditahan.",
	"akun-diaktifkan":           "Akun diaktifkan lagi. Tugas yang ditahan karena nonaktif kembali antre bila jadwalnya masih layak.",
	"sandi-diganti":             "Kata sandi Anda diganti. Sesi lama di perangkat lain sudah dicabut.",
}

func flashNotice(r *http.Request) string {
	return flashMessages[r.URL.Query().Get("flash")]
}

func redirectFlash(w http.ResponseWriter, r *http.Request, path, code string) {
	http.Redirect(w, r, path+"?flash="+code, http.StatusSeeOther)
}

// originRequest mengembalikan origin publik untuk Redirect URI OAuth.
// Bila AWANPLOD_PUBLIC_ORIGIN diisi, origin dipin ke nilai itu dan Host
// request diabaikan — Host asing di belakang reverse proxy tidak bisa
// menggeser Redirect URI. Tanpa pin, origin diturunkan dari request:
// skema dari TLS langsung atau X-Forwarded-Proto bila TRUST_PROXY
// aktif, host dari r.Host apa adanya; reverse proxy wajib meneruskan
// Host asli domain publik (mis. awanplod.awanservers.com).
// X-Forwarded-Host sengaja tidak dipercaya agar Redirect URI tidak bisa
// dibelokkan header palsu.
func (s *Server) originRequest(r *http.Request) string {
	if s.publicOrigin != "" {
		return s.publicOrigin
	}
	scheme := "http"
	if s.isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) redirectURI(r *http.Request) string {
	return s.originRequest(r) + oauthCallbackPath
}

// googleCredentials membaca kredensial OAuth dan mendekripsi Client
// Secret untuk pemakaian server. Jalur refresh token bersama worker
// ada di internal/googleauth; di sini hanya delegasi.
func (s *Server) googleCredentials(ctx context.Context) (clientID, clientSecret string, err error) {
	return s.tokens.Credentials(ctx)
}

// accessTokenFor menukar refresh token terenkripsi menjadi access token
// segar lewat jalur bersama internal/googleauth (validasi scope +
// penyimpanan rotasi refresh token). Worker unggahan memakai jalur
// yang sama persis.
func (s *Server) accessTokenFor(ctx context.Context, contextName, refreshTokenEnc string, requiredScopes []string) (string, error) {
	return s.tokens.AccessTokenFor(ctx, contextName, refreshTokenEnc, requiredScopes)
}

// statusFromError memetakan kegagalan validasi ke status tersimpan.
func statusFromError(err error) (status, message string) {
	return googleauth.StatusFromError(err)
}

func statusLabel(status string) (label, class string) {
	switch status {
	case store.StatusConnected:
		return "Terhubung", "badge-ok"
	case store.StatusNeedsRelink:
		return "Perlu tautkan ulang", "badge-danger"
	default:
		return "Bermasalah", "badge-warn"
	}
}

// namaBulanID adalah singkatan bulan Bahasa Indonesia; Format bawaan
// Go memakai singkatan Inggris (Dec, Aug, Oct) yang tidak cocok di
// panel berbahasa Indonesia.
var namaBulanID = [...]string{"", "Jan", "Feb", "Mar", "Apr", "Mei", "Jun",
	"Jul", "Agu", "Sep", "Okt", "Nov", "Des"}

// formatTanggalID memformat waktu yang sudah berada di zona tampilnya
// menjadi "2 Des 2026 15:04" (tanpa label zona; pemanggil menambahnya).
func formatTanggalID(t time.Time) string {
	return t.Format("2 ") + namaBulanID[int(t.Month())] + t.Format(" 2006 15:04")
}

// formatWaktu menampilkan waktu cek terakhir dalam WIB (UTC+7, tanpa DST).
func formatWaktu(t time.Time) string {
	if t.IsZero() {
		return "belum pernah dicek"
	}
	return formatTanggalID(t.In(time.FixedZone("WIB", 7*60*60))) + " WIB"
}

func viewChannel(ch store.Channel) channelView {
	label, class := statusLabel(ch.Status)
	handle, publicURL := "", "https://www.youtube.com/channel/"+ch.YouTubeChannelID
	if ch.Handle != "" {
		handle = "@" + ch.Handle
		publicURL = "https://www.youtube.com/@" + ch.Handle
	}
	return channelView{
		ID:            ch.ID,
		YouTubeID:     ch.YouTubeChannelID,
		Title:         ch.Title,
		Handle:        handle,
		PublicURL:     publicURL,
		OwnerUserID:   ch.OwnerUserID,
		OwnerUsername: ch.OwnerUsername,
		StatusLabel:   label,
		StatusClass:   class,
		LastChecked:   formatWaktu(ch.LastCheckedAt),
		LastError:     ch.LastError,
		// Tautkan ulang selalu ditawarkan: channel terhubung pun
		// mungkin perlu izin baru (analytics menu Laporan). Channel
		// berbeda tetap ditolak server.
		CanRelink: true,
	}
}

// --- Pengaturan kredensial OAuth ---

func (s *Server) settingsData(r *http.Request, user *store.User) (pageData, error) {
	data := pageData{
		Title:       "Pengaturan",
		User:        viewUser(user),
		RedirectURI: s.redirectURI(r),
	}
	if r.URL.Query().Get("flash") == "kredensial-belum" {
		data.Error = flashMessages["kredensial-belum"]
	} else {
		data.Notice = flashNotice(r)
	}
	if r.URL.Query().Get("flash") == "kredensial-json-redirect" {
		// Teks tetap + Redirect URI AwanPlod sendiri (bukan teks
		// bebas dari URL/file), jadi aman ditampilkan.
		data.OAuthWarning = "Peringatan: daftar Authorized redirect URIs pada OAuth Client di file JSON itu belum memuat Redirect URI AwanPlod. " +
			"Tambahkan nilai ini persis di Google Cloud (Clients > OAuth Client > Authorized redirect URIs), kalau tidak penautan channel akan ditolak Google dengan redirect_uri_mismatch: " +
			data.RedirectURI
	}
	creds, err := s.store.GoogleCredentials(r.Context())
	if errors.Is(err, store.ErrNotFound) {
		return data, nil
	}
	if err != nil {
		return data, err
	}
	data.CredentialsSet = true
	data.ClientID = creds.ClientID
	return data, nil
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, user *store.User) {
	data, err := s.settingsData(r, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "settings.html", data)
}

func (s *Server) handleSaveCredentials(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	clientID := strings.TrimSpace(r.PostFormValue("client_id"))
	clientSecret := strings.TrimSpace(r.PostFormValue("client_secret"))

	fail := func(msg string) {
		data, err := s.settingsData(r, user)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		data.Error = msg
		data.ClientID = clientID // Client ID boleh ditampilkan balik; secret tidak.
		s.render(w, r, http.StatusBadRequest, "settings.html", data)
	}

	if clientID == "" || strings.ContainsAny(clientID, " \t\r\n") || len(clientID) > 512 {
		fail("Client ID wajib diisi dan tidak boleh mengandung spasi.")
		return
	}
	if strings.ContainsAny(clientSecret, " \t\r\n") || len(clientSecret) > 512 {
		fail("Client Secret tidak boleh mengandung spasi.")
		return
	}

	if err := s.storeGoogleCredentials(ctx, user, clientID, clientSecret,
		"Kredensial OAuth Google disimpan di Pengaturan."); err != nil {
		if errors.Is(err, errClientSecretRequired) {
			fail("Client Secret wajib diisi.")
			return
		}
		s.serverError(w, r, err)
		return
	}
	redirectFlash(w, r, "/pengaturan", "kredensial-tersimpan")
}

// errClientSecretRequired: secret kosong dan belum ada yang tersimpan.
var errClientSecretRequired = errors.New("client secret wajib diisi")

// storeGoogleCredentials adalah jalur simpan kredensial OAuth yang
// sama untuk form tempel manual dan upload file JSON: secret
// terenkripsi AES-256-GCM, tidak tampil balik, log aktivitas tanpa
// nilai kredensial. Secret kosong = pertahankan yang tersimpan.
// Mengganti Client ID menandai semua channel perlu tautkan ulang.
func (s *Server) storeGoogleCredentials(ctx context.Context, user *store.User, clientID, clientSecret, logMessage string) error {
	existing, err := s.store.GoogleCredentials(ctx)
	hasExisting := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	secretEnc := ""
	if clientSecret != "" {
		secretEnc, err = s.box.Encrypt(secretbox.ContextGoogleClientSecret, clientSecret)
		if err != nil {
			return err
		}
	} else if hasExisting {
		secretEnc = existing.ClientSecretEnc
	} else {
		return errClientSecretRequired
	}
	clientIDChanged := hasExisting && existing.ClientID != clientID
	if err := s.store.SaveGoogleCredentials(ctx, clientID, secretEnc); err != nil {
		return err
	}
	if clientIDChanged {
		// Refresh token lama diterbitkan untuk client lain: tandai
		// semua tautan perlu ditautkan ulang agar statusnya jujur.
		if err := s.store.MarkAllGoogleNeedsRelink(ctx,
			"Client ID Google diganti. Tautkan ulang akun ini."); err != nil {
			return err
		}
	}
	s.logActivity(ctx, user.ID, user, "kredensial_tersimpan", logMessage, 0, 0)
	return nil
}

// maxClientSecretJSONBytes membatasi file client_secret JSON yang
// diupload. File asli Google hanya beberapa ratus byte.
const maxClientSecretJSONBytes = 64 << 10

// parseClientSecretJSON membaca file client_secret_*.json unduhan
// Google Cloud. Hanya tipe Web application (kunci "web") yang
// diterima: AwanPlod butuh Redirect URI web untuk callback OAuth,
// client tipe Desktop ("installed") tidak punya itu dan ditolak.
// Pesan error bahasa manusia, tanpa menggemakan isi file.
func parseClientSecretJSON(data []byte) (clientID, clientSecret string, redirectURIs []string, errMsg string) {
	var doc struct {
		Web *struct {
			ClientID     string   `json:"client_id"`
			ClientSecret string   `json:"client_secret"`
			RedirectURIs []string `json:"redirect_uris"`
		} `json:"web"`
		Installed json.RawMessage `json:"installed"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", "", nil, "File itu bukan JSON yang valid. Upload file client_secret_....json yang diunduh dari Google Cloud saat membuat OAuth Client, jangan diubah isinya."
	}
	if doc.Web == nil {
		if doc.Installed != nil {
			return "", "", nil, "File JSON itu untuk OAuth Client tipe Desktop app (installed). AwanPlod butuh tipe Web application karena penautan channel memakai Redirect URI web. Buat OAuth Client baru jenis Web application di Google Cloud, lalu upload file JSON-nya."
		}
		return "", "", nil, "File JSON itu bukan file client_secret Google (tidak ada bagian web). Upload file yang diunduh dari Google Cloud saat membuat OAuth Client jenis Web application."
	}
	clientID = strings.TrimSpace(doc.Web.ClientID)
	clientSecret = strings.TrimSpace(doc.Web.ClientSecret)
	if clientID == "" {
		return "", "", nil, "File JSON itu tidak memuat client_id. Unduh ulang file client_secret dari Google Cloud lalu upload lagi."
	}
	if !strings.HasSuffix(clientID, ".apps.googleusercontent.com") || strings.ContainsAny(clientID, " \t\r\n") || len(clientID) > 512 {
		return "", "", nil, "client_id di file JSON itu tidak berbentuk Client ID Google (harus berakhiran .apps.googleusercontent.com). Pastikan file-nya client_secret OAuth Client dari Google Cloud."
	}
	if clientSecret == "" {
		return "", "", nil, "File JSON itu tidak memuat client_secret. Unduh ulang file client_secret dari Google Cloud (secret hanya tampil sekali saat client dibuat) lalu upload lagi, atau tempel manual di form di atas."
	}
	if strings.ContainsAny(clientSecret, " \t\r\n") || len(clientSecret) > 512 {
		return "", "", nil, "client_secret di file JSON itu tidak valid. Unduh ulang file client_secret dari Google Cloud lalu upload lagi."
	}
	return clientID, clientSecret, doc.Web.RedirectURIs, ""
}

// handleUploadCredentialsJSON menerima upload file client_secret
// JSON Google (admin saja, CSRF middleware). File dibaca dari
// memori, tidak disimpan ke disk; kredensial disimpan lewat jalur
// yang sama dengan form tempel manual.
func (s *Server) handleUploadCredentialsJSON(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	fail := func(msg string) {
		data, err := s.settingsData(r, user)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		data.OAuthError = msg
		s.render(w, r, http.StatusBadRequest, "settings.html", data)
	}
	file, header, err := r.FormFile("client_secret_json")
	if err != nil {
		fail("Pilih dulu file client_secret_....json dari Google Cloud, lalu klik Upload File JSON.")
		return
	}
	defer file.Close()
	if header.Size > maxClientSecretJSONBytes {
		fail("File JSON terlalu besar (maksimal 64 KB). File client_secret dari Google Cloud hanya beberapa ratus byte; pastikan file yang dipilih benar.")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxClientSecretJSONBytes+1))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if len(data) > maxClientSecretJSONBytes {
		fail("File JSON terlalu besar (maksimal 64 KB). File client_secret dari Google Cloud hanya beberapa ratus byte; pastikan file yang dipilih benar.")
		return
	}
	clientID, clientSecret, redirectURIs, errMsg := parseClientSecretJSON(data)
	if errMsg != "" {
		fail(errMsg)
		return
	}
	if err := s.storeGoogleCredentials(ctx, user, clientID, clientSecret,
		"Kredensial OAuth Google diperbarui via file JSON di Pengaturan."); err != nil {
		s.serverError(w, r, err)
		return
	}
	// Redirect URI belum terdaftar bukan alasan menolak simpan
	// (admin bisa menambahkannya di Google Cloud sesudah ini),
	// tapi wajib diperingatkan mencolok, jangan diam.
	redirectOK := false
	for _, uri := range redirectURIs {
		if strings.TrimSpace(uri) == s.redirectURI(r) {
			redirectOK = true
			break
		}
	}
	code := "kredensial-json-tersimpan"
	if !redirectOK {
		code = "kredensial-json-redirect"
	}
	http.Redirect(w, r, "/pengaturan?flash="+code+"#tab=oauth", http.StatusSeeOther)
}

// --- Daftar channel ---

// handleChannels menampilkan halaman Channel. Admin melihat semua
// channel + pemiliknya dan bisa menautkan untuk akun tujuan;
// pengguna hanya channel miliknya (1 akun = 1 channel) dan bisa
// menautkan channel-nya sendiri.
func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	data := pageData{Title: "Channel YouTube", User: viewUser(user), Notice: flashNotice(r)}
	if _, err := s.store.GoogleCredentials(ctx); errors.Is(err, store.ErrNotFound) {
		data.Error = flashMessages["kredensial-belum"]
	}
	if user.Role == store.RoleAdmin {
		channels, err := s.store.ListChannels(ctx)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		pageChannels, page, pages := paginate(channels, requestedPage(r, "halaman"))
		data.ChannelsPg = pageNav(r, "/channel", "halaman", page, pages, len(channels), "")
		for _, ch := range pageChannels {
			data.Channels = append(data.Channels, viewChannel(ch))
		}
		// Akun tujuan penautan: akun aktif yang belum punya channel,
		// atau channel-nya perlu tautkan ulang.
		stats, err := s.store.ListUserStats(ctx)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		needsRelink := map[int64]bool{}
		for _, ch := range channels {
			if ch.OwnerUserID > 0 && ch.Status != store.StatusConnected {
				needsRelink[ch.OwnerUserID] = true
			}
		}
		for _, st := range stats {
			if !st.User.Active {
				continue
			}
			if st.ChannelID == 0 || needsRelink[st.User.ID] {
				target := panelUserView{
					ID: st.User.ID, Username: st.User.Username,
					RoleLabel: roleLabel(st.User.Role), IsSelf: st.User.ID == user.ID,
					ChannelTitle: st.ChannelTitle,
				}
				data.LinkTargets = append(data.LinkTargets, target)
				if st.ChannelID == 0 {
					data.PairTargets = append(data.PairTargets, target)
				}
			}
		}
	} else {
		ch, err := s.store.ChannelByOwner(ctx, user.ID)
		if err == nil {
			view := viewChannel(ch)
			data.OwnChannel = &view
			data.Channels = append(data.Channels, view)
		} else if !errors.Is(err, store.ErrNotFound) {
			s.serverError(w, r, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, "channels.html", data)
}

// --- Alur OAuth ---

// handleStartOAuth memulai penautan channel dua jalur (konfirmasi
// user 2026-12-22): pengguna menautkan channel-nya sendiri; admin
// memilih akun tujuan (target_user_id) lalu memasangkan channel ke
// akun itu. State OAuth mengikat siapa yang memulai + akun tujuan
// server-side; parameter callback tidak bisa mengubah tujuan.
// Akun yang sudah punya channel terhubung tidak bisa ditimpa:
// admin harus memutuskan ikatan lama dulu (tautkan ulang channel
// yang sama yang perlu relink tetap boleh).
func (s *Server) handleStartOAuth(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	// Tentukan akun tujuan.
	target := *user
	if raw := strings.TrimSpace(r.PostFormValue("target_user_id")); raw != "" {
		targetID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || targetID <= 0 {
			s.oauthError(w, r, user, http.StatusBadRequest,
				"Akun tujuan penautan tidak dikenal. Muat ulang halaman Channel lalu coba lagi.")
			return
		}
		if user.Role != store.RoleAdmin && targetID != user.ID {
			s.oauthError(w, r, user, http.StatusForbidden,
				"Pengguna hanya bisa menautkan channel untuk akunnya sendiri.")
			return
		}
		if targetID != user.ID {
			found, err := s.store.UserByID(ctx, targetID)
			if errors.Is(err, store.ErrNotFound) {
				s.oauthError(w, r, user, http.StatusBadRequest,
					"Akun tujuan penautan tidak ditemukan. Muat ulang halaman Channel lalu coba lagi.")
				return
			}
			if err != nil {
				s.serverError(w, r, err)
				return
			}
			target = found
		}
	}
	if !target.Active {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Akun tujuan sedang dinonaktifkan. Aktifkan dulu dari menu Pengguna, lalu tautkan channel.")
		return
	}
	// Akun yang sudah punya channel terhubung tetap boleh memulai
	// penautan: itu jalur tautkan ulang channel yang sama (mis.
	// menambah izin analytics menu Laporan). Channel yang berbeda
	// tetap ditolak di akhir oleh UpsertChannel (satu akun satu
	// channel), jadi ikatan tidak bisa diganti diam-diam.
	if _, err := s.store.ChannelByOwner(ctx, target.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.serverError(w, r, err)
		return
	}

	clientID, _, err := s.googleCredentials(ctx)
	if errors.Is(err, store.ErrNotFound) {
		if user.Role == store.RoleAdmin {
			redirectFlash(w, r, "/pengaturan", "kredensial-belum")
		} else {
			s.oauthError(w, r, user, http.StatusBadRequest,
				"Kredensial OAuth Google belum diisi admin, jadi channel belum bisa ditautkan. Hubungi admin.")
		}
		return
	}
	if errors.Is(err, secretbox.ErrDecrypt) {
		s.oauthError(w, r, user, http.StatusInternalServerError,
			"Client Secret tersimpan tidak bisa dibuka (AWANPLOD_SECRET mungkin berganti). Minta admin mengisi ulang kredensial OAuth di Pengaturan.")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}

	sessionCookie, err := r.Cookie(sessionCookie)
	if err != nil || sessionCookie.Value == "" {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	state, err := auth.NewToken()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	redirectURI := s.redirectURI(r)
	if err := s.store.CreateOAuthState(ctx, auth.HashToken(state), store.OAuthState{
		SessionID:    auth.HashToken(sessionCookie.Value),
		UserID:       user.ID,
		TargetUserID: target.ID,
		Purpose:      store.PurposeChannel,
		RedirectURI:  redirectURI,
		ExpiresAt:    s.nowTime().Add(oauthStateTTL),
	}); err != nil {
		s.serverError(w, r, err)
		return
	}

	http.Redirect(w, r, s.google.AuthCodeURL(clientID, redirectURI, state, googleapi.ChannelScopes),
		http.StatusSeeOther)
}

// oauthError menampilkan halaman galat penautan dengan pesan bahasa
// manusia. Pesan tidak ditaruh di URL.
func (s *Server) oauthError(w http.ResponseWriter, r *http.Request, user *store.User, status int, message string) {
	s.render(w, r, status, "galat.html", pageData{
		Title: "Penautan Gagal",
		User:  viewUser(user),
		Error: message,
	})
}

// handleOAuthCallback menerima redirect balik dari Google. State wajib
// cocok dengan yang disimpan (terikat sesi + admin + tujuan), belum
// kedaluwarsa, dan hanya bisa dipakai sekali.
func (s *Server) handleOAuthCallback(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	query := r.URL.Query()

	state, err := s.store.ConsumeOAuthState(ctx, auth.HashToken(query.Get("state")))
	if err != nil {
		// State tidak dikenal / sudah dipakai / palsu.
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Tautan penautan tidak valid atau sudah dipakai. Mulai lagi dari tombol Tautkan.")
		return
	}
	sessionCookie, cookieErr := r.Cookie(sessionCookie)
	if cookieErr != nil || auth.HashToken(sessionCookie.Value) != state.SessionID ||
		state.UserID != user.ID {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Penautan ini dimulai dari sesi lain. Mulai lagi dari tombol Tautkan di sesi ini.")
		return
	}
	if !s.nowTime().Before(state.ExpiresAt) {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Tautan penautan sudah kedaluwarsa. Mulai lagi dari tombol Tautkan.")
		return
	}
	if googleErr := query.Get("error"); googleErr != "" {
		status := http.StatusBadRequest
		message := "Google menolak penautan. Coba lagi dari tombol Tautkan."
		if googleErr == "access_denied" {
			message = "Penautan dibatalkan atau izin ditolak di halaman Google. Tidak ada yang berubah."
		}
		s.oauthError(w, r, user, status, message)
		return
	}
	code := query.Get("code")
	if code == "" {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Google tidak mengirim kode penautan. Mulai lagi dari tombol Tautkan.")
		return
	}

	clientID, clientSecret, err := s.googleCredentials(ctx)
	if err != nil {
		s.oauthError(w, r, user, http.StatusInternalServerError,
			"Kredensial OAuth Google tidak bisa dibaca. Periksa halaman Pengaturan.")
		return
	}
	tokens, err := s.google.ExchangeCode(ctx, clientID, clientSecret, code, state.RedirectURI)
	if err != nil {
		s.oauthError(w, r, user, http.StatusBadGateway, err.Error())
		return
	}
	// Granular consent: pengguna bisa menyetujui sebagian izin saja
	// (mis. hanya youtube.readonly). Bila field scope ada di respons,
	// pastikan mencakup semua scope tujuan sebelum menyimpan apa pun;
	// scope absen berarti sama dengan yang diminta (RFC 6749).
	if err := tokens.CheckScopes(googleapi.ChannelScopes); err != nil {
		s.oauthError(w, r, user, http.StatusBadRequest,
			err.Error()+" Tidak ada tautan yang disimpan.")
		return
	}
	if tokens.RefreshToken == "" {
		// Tanpa refresh token, tautan mati begitu access token habis.
		// Jangan simpan apa pun; jangan revoke otomatis (bisa mematikan
		// tautan lain milik akun yang sama).
		s.oauthError(w, r, user, http.StatusBadGateway,
			"Google tidak memberikan refresh token, jadi tautan tidak bisa disimpan. "+
				"Putuskan akses AwanPlod di pengaturan keamanan akun Google (izin pihak ketiga), lalu tautkan ulang dan setujui semua izin.")
		return
	}

	switch state.Purpose {
	case store.PurposeChannel:
		// Akun tujuan hanya dari state server-side; parameter
		// callback (mis. target_user_id kiriman) diabaikan total.
		s.finishChannelLink(w, r, user, state, tokens)
	default:
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Tujuan penautan tidak dikenal. Mulai lagi dari tombol Tautkan.")
	}
}

// finishChannelLink menyimpan channel hasil penautan untuk akun
// tujuan dari state OAuth (pengguna sendiri atau dipilih admin),
// menegakkan 1 akun = 1 channel. Akun Google yang mengelola lebih
// dari satu channel (brand) ditolak kecuali salah satunya adalah
// channel yang sudah terikat akun tujuan (tautkan ulang): AwanPlod
// tidak menebak channel mana yang dimaksud.
func (s *Server) finishChannelLink(w http.ResponseWriter, r *http.Request, user *store.User, state store.OAuthState, tokens googleapi.Tokens) {
	ctx := r.Context()
	target, err := s.store.UserByID(ctx, state.TargetUserID)
	if errors.Is(err, store.ErrNotFound) {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Akun tujuan penautan sudah tidak ada. Mulai lagi dari halaman Channel.")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !target.Active {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Akun tujuan sedang dinonaktifkan, jadi channel tidak disimpan. Aktifkan akun itu dulu, lalu tautkan lagi.")
		return
	}
	channels, err := s.google.ListMyChannels(ctx, tokens.AccessToken)
	if err != nil {
		s.oauthError(w, r, user, http.StatusBadGateway, err.Error())
		return
	}
	if len(channels) == 0 {
		s.oauthError(w, r, user, http.StatusBadRequest,
			"Akun Google ini tidak punya channel YouTube. Buat channel dulu di YouTube, atau tautkan akun yang benar.")
		return
	}
	chosen := channels[0]
	if len(channels) > 1 {
		existing, err := s.store.ChannelByOwner(ctx, target.ID)
		found := false
		if err == nil {
			for _, ch := range channels {
				if ch.ID == existing.YouTubeChannelID {
					chosen = ch
					found = true
				}
			}
		}
		if !found {
			titles := make([]string, 0, len(channels))
			for _, ch := range channels {
				titles = append(titles, ch.Title)
			}
			s.oauthError(w, r, user, http.StatusBadRequest, fmt.Sprintf(
				"Akun Google ini mengelola %d channel (%s), sedangkan satu akun AwanPlod terikat tepat satu channel. Masuk ke Google sebagai channel tujuan saja (mis. akun brand channel itu), lalu tautkan lagi. Tidak ada yang disimpan.",
				len(channels), strings.Join(titles, ", ")))
			return
		}
	}
	enc, err := s.box.Encrypt(secretbox.ContextChannelRefreshToken, tokens.RefreshToken)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	saved, err := s.store.UpsertChannel(ctx, chosen.ID, chosen.Title, chosen.Handle, enc, target.ID)
	if errors.Is(err, store.ErrUserAlreadyHasChannel) {
		s.oauthError(w, r, user, http.StatusBadRequest, fmt.Sprintf(
			"Akun %s sudah terikat channel lain (satu akun satu channel), jadi channel %q tidak disimpan. Admin harus memutuskan ikatan lama dulu.",
			target.Username, chosen.Title))
		return
	}
	if errors.Is(err, store.ErrChannelOwnedByOther) {
		s.oauthError(w, r, user, http.StatusBadRequest, fmt.Sprintf(
			"Channel %q sudah dimiliki akun AwanPlod lain, jadi tidak bisa dipasangkan ke akun %s.",
			chosen.Title, target.Username))
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if target.ID == user.ID {
		s.logActivity(ctx, target.ID, user, "channel_ditautkan",
			fmt.Sprintf("Channel %q ditautkan oleh pengguna sendiri (%s).", saved.Title, user.Username),
			0, saved.ID)
	} else {
		s.logActivity(ctx, target.ID, user, "channel_ditautkan",
			fmt.Sprintf("Channel %q ditautkan oleh admin %s untuk akun %s.", saved.Title, user.Username, target.Username),
			0, saved.ID)
	}
	redirectFlash(w, r, "/channel", "channel-terhubung")
}

// --- Cek status & putus ---

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// handleCheckChannel memvalidasi channel: refresh token masih bisa
// ditukar dan channel masih milik akun itu. Hasil disimpan sebagai
// status + waktu cek terakhir.
func (s *Server) handleCheckChannel(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	id, ok := pathID(r)
	if !ok {
		s.notFound(w, r, user)
		return
	}
	ch, err := s.store.ChannelByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, user)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	// Pengguna hanya boleh memeriksa channel miliknya; channel orang
	// lain dijawab 404 agar keberadaannya tidak bocor.
	if user.Role != store.RoleAdmin && ch.OwnerUserID != user.ID {
		s.notFound(w, r, user)
		return
	}

	accessToken, err := s.accessTokenFor(ctx, secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc, googleapi.UploadScopes)
	if err == nil {
		var channels []googleapi.Channel
		channels, err = s.google.ListMyChannels(ctx, accessToken)
		if err == nil {
			found := false
			for _, mine := range channels {
				if mine.ID == ch.YouTubeChannelID {
					found = true
					title := mine.Title
					if title == "" {
						title = ch.Title
					}
					if title != ch.Title || mine.Handle != ch.Handle {
						s.store.UpdateChannelIdentity(ctx, ch.ID, title, mine.Handle)
					}
				}
			}
			if !found {
				err = &googleapi.Error{Code: "channel-hilang",
					Message: "Channel ini tidak lagi ditemukan di akun Google yang tertaut (mungkin dihapus atau dipindah). Tautkan ulang dengan akun yang benar."}
			}
		}
	}

	if err != nil {
		status, message := statusFromError(err)
		if err := s.store.UpdateChannelStatus(ctx, ch.ID, status, message); err != nil {
			s.serverError(w, r, err)
			return
		}
	} else if err := s.store.UpdateChannelStatus(ctx, ch.ID, store.StatusConnected, ""); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirectFlash(w, r, "/channel", "cek-selesai")
}

// refreshTokenStillUsed melaporkan apakah refresh token yang sama masih
// dipakai baris channel lain (mis. akun brand dengan beberapa
// channel dari satu penautan). Bila masih dipakai, token tidak dicabut
// di Google agar tautan lain tidak ikut mati.
//
// Fail-closed: daftar baris gagal dibaca atau ada token tersimpan yang
// tidak bisa dibuka berarti tidak bisa dipastikan token ini bebas —
// anggap masih dipakai dan jangan revoke. Melewatkan revoke hanya
// menyisakan grant yatim di Google; revoke yang salah mematikan
// tautan lain yang masih hidup.
func (s *Server) refreshTokenStillUsed(ctx context.Context, refreshToken string) bool {
	channels, err := s.store.ListChannels(ctx)
	if err != nil {
		return true
	}
	for _, ch := range channels {
		plain, err := s.box.Decrypt(secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc)
		if err != nil || plain == refreshToken {
			return true
		}
	}
	return false
}

// revokeBestEffort mencabut token di Google sesudah baris lokal dihapus.
// Kegagalan revoke tidak menggagalkan pemutusan lokal dan tidak
// membocorkan token ke log.
func (s *Server) revokeBestEffort(ctx context.Context, contextName, refreshTokenEnc string) {
	refreshToken, err := s.box.Decrypt(contextName, refreshTokenEnc)
	if err != nil || refreshToken == "" {
		return
	}
	if s.refreshTokenStillUsed(ctx, refreshToken) {
		return
	}
	revokeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.google.Revoke(revokeCtx, refreshToken); err != nil {
		log.Printf("revoke token Google gagal (tautan lokal sudah dihapus): %v", err)
	}
}

// disconnectChannel memutuskan satu channel (khusus admin di semua
// jalur): baris + token lokal dihapus, token dicabut di Google bila
// tidak dipakai channel lain, dan dicatat di log pemilik channel.
func (s *Server) disconnectChannel(r *http.Request, user *store.User, ch store.Channel) error {
	ctx := r.Context()
	if err := s.store.DeleteChannel(ctx, ch.ID); err != nil {
		return err
	}
	s.revokeBestEffort(ctx, secretbox.ContextChannelRefreshToken, ch.RefreshTokenEnc)
	subjectID := ch.OwnerUserID
	if subjectID == 0 {
		subjectID = user.ID
	}
	s.logActivity(ctx, subjectID, user, "channel_diputuskan",
		fmt.Sprintf("Ikatan channel %q diputuskan oleh admin %s.", ch.Title, user.Username),
		0, ch.ID)
	return nil
}

func (s *Server) handleDisconnectChannel(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	id, ok := pathID(r)
	if !ok {
		s.notFound(w, r, user)
		return
	}
	ch, err := s.store.ChannelByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r, user)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.disconnectChannel(r, user, ch); err != nil {
		s.serverError(w, r, err)
		return
	}
	redirectFlash(w, r, "/channel", "channel-putus")
}
