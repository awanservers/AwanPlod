package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

// reportCacheTTL: hasil laporan per channel+rentang disimpan 30 menit
// agar membuka menu berulang tidak membakar kuota API. Lewat TTL,
// data lama tetap disajikan seketika sambil diperbarui di latar
// (halaman menampilkan jam data diambil, jadi tidak menyesatkan);
// tombol Muat Ulang (?segar=1) memaksa ambil baru saat itu juga.
const reportCacheTTL = 30 * time.Minute

// Keadaan data impressions (Reporting API) untuk catatan panel.
const (
	reachReady       = "ready"       // ada data tersimpan
	reachWaiting     = "waiting"     // job ada, laporan pertama belum siap
	reachUnavailable = "unavailable" // Reporting API belum di-enable / izin kurang
	reachError       = "error"       // sinkron gagal sementara, data lama tetap tampil
)

type reportBundle struct {
	videos         []googleapi.VideoInfo
	metrics        map[string]googleapi.VideoMetrics
	analytics      bool // false = izin analytics belum ada / API belum aktif
	reach          map[string]store.ReachAggregate
	reachState     string
	reachJob       googleapi.ReachJob
	traffic        map[string][]googleapi.TrafficSource
	subsTotal      int64
	subsHidden     bool
	subsKnown      bool
	subsDelta      int64
	subsDeltaKnown bool
	fetchedAt      time.Time
}

type reportRow struct {
	Title       string
	URL         string
	Published   string // tanggal tayang, zona browser via data-publish-at
	PublishedAt string // RFC3339 untuk data-publish-at
	Views       string
	Impressions string
	CTR         string
	WatchHours  string
	AvgDuration string
	AvgPercent  string
	Subs        string
	Likes       string
	Traffic     string
	Restriction string
}

type stockRow struct {
	Title     string
	URL       string
	PublishAt string // RFC3339, ditampilkan zona browser
}

type reportView struct {
	ChannelID    int64
	ChannelTitle string
	Channels     []channelView // pilihan admin; kosong untuk pengguna
	Range        string
	Sort         string
	Search       string
	Rows         []reportRow
	Page         pageView
	Stock        []stockRow
	StockPage    pageView
	StockCount   int
	NoChannel    bool
	NoAnalytics  bool
	ReachNote    string
	SubsLine     string
	FetchedAt    string
}

// handleReport menampilkan menu Laporan: performa per video (default
// terbaru) + stok terjadwal. Pengguna hanya channel sendiri; admin
// memilih channel lewat ?channel=. Channel orang lain untuk pengguna
// dijawab 404.
func (s *Server) handleReport(w http.ResponseWriter, r *http.Request, user *store.User) {
	ctx := r.Context()
	data := pageData{Title: "Laporan", User: viewUser(user), Notice: flashNotice(r)}
	view := &reportView{Range: "28", Sort: "terbaru"}
	data.Report = view

	rangeKey := r.URL.Query().Get("rentang")
	switch rangeKey {
	case "7", "28", "90", "semua":
		view.Range = rangeKey
	}
	switch sortKey := r.URL.Query().Get("urut"); sortKey {
	case "terbaru", "views", "watchtime", "persen", "impressions", "ctr":
		view.Sort = sortKey
	}
	view.Search = strings.TrimSpace(r.URL.Query().Get("cari"))

	var ch store.Channel
	if user.Role == store.RoleAdmin {
		channels, err := s.store.ListChannels(ctx)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, c := range channels {
			view.Channels = append(view.Channels, viewChannel(c))
		}
		if len(channels) == 0 {
			view.NoChannel = true
			s.render(w, r, http.StatusOK, "laporan.html", data)
			return
		}
		ch = channels[0]
		if raw := r.URL.Query().Get("channel"); raw != "" {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				s.notFound(w, r, user)
				return
			}
			found := false
			for _, c := range channels {
				if c.ID == id {
					ch, found = c, true
				}
			}
			if !found {
				s.notFound(w, r, user)
				return
			}
		}
	} else {
		own, err := s.store.ChannelByOwner(ctx, user.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.serverError(w, r, err)
			return
		}
		// Pengguna meminta channel lain: 404, keberadaannya tidak bocor.
		if raw := r.URL.Query().Get("channel"); raw != "" {
			if id, perr := strconv.ParseInt(raw, 10, 64); perr != nil || errors.Is(err, store.ErrNotFound) || id != own.ID {
				s.notFound(w, r, user)
				return
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			view.NoChannel = true
			s.render(w, r, http.StatusOK, "laporan.html", data)
			return
		}
		ch = own
	}
	view.ChannelID = ch.ID
	view.ChannelTitle = ch.Title

	bundle, err := s.reportData(ctx, ch, view.Range, r.URL.Query().Get("segar") == "1")
	if err != nil {
		data.Error = reportErrorMessage(err)
		s.render(w, r, http.StatusOK, "laporan.html", data)
		return
	}
	view.NoAnalytics = !bundle.analytics
	view.ReachNote = reachNote(bundle.reachState, bundle.reachJob, s.nowTime())
	view.SubsLine = subsLine(bundle)
	view.FetchedAt = formatWaktu(bundle.fetchedAt)
	now := s.nowTime()
	allRows := buildReportRows(bundle, view.Sort, view.Search, now)
	pageRows, page, pages := paginate(allRows, requestedPage(r, "halaman"))
	view.Rows = pageRows
	view.Page = pageNav(r, "/laporan", "halaman", page, pages, len(allRows), "#tab=performa")
	allStock := buildStockRows(bundle.videos, now)
	pageStock, spage, spages := paginate(allStock, requestedPage(r, "halaman_stok"))
	view.Stock = pageStock
	view.StockPage = pageNav(r, "/laporan", "halaman_stok", spage, spages, len(allStock), "#tab=stok")
	view.StockCount = len(allStock)
	s.render(w, r, http.StatusOK, "laporan.html", data)
}

func reportErrorMessage(err error) string {
	if errors.Is(err, store.ErrNotFound) {
		return "Kredensial OAuth Google belum diisi admin, jadi laporan belum bisa diambil."
	}
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return "Laporan tidak bisa diambil dari YouTube. " + apiErr.Message
	}
	return "Laporan tidak bisa diambil. Coba Muat Ulang; bila berulang, periksa koneksi channel di menu Channel."
}

// reportData mengambil (atau memakai cache) daftar video + analytics
// satu channel pada satu rentang. Kegagalan analytics karena izin/API
// belum aktif tidak menggagalkan laporan: tabel tetap tampil dari Data
// API dan NoAnalytics menandai pesan tautkan ulang.
func (s *Server) reportData(ctx context.Context, ch store.Channel, rangeKey string, fresh bool) (reportBundle, error) {
	key := fmt.Sprintf("%d|%s", ch.ID, rangeKey)
	if !fresh {
		s.reportMu.Lock()
		cached, ok := s.reportCache[key]
		s.reportMu.Unlock()
		if ok {
			if s.nowTime().Sub(cached.fetchedAt) >= reportCacheTTL {
				s.refreshReportBackground(key, ch, rangeKey)
			}
			return cached, nil
		}
	}
	return s.fetchReport(ctx, key, ch, rangeKey)
}

// refreshReportBackground memperbarui satu entri cache laporan di
// latar, satu kali jalan per channel+rentang. Kegagalan membiarkan
// data lama tetap tampil; percobaan berikutnya saat halaman dibuka
// lagi sesudah TTL.
func (s *Server) refreshReportBackground(key string, ch store.Channel, rangeKey string) {
	s.reportMu.Lock()
	if s.reportRefreshing == nil {
		s.reportRefreshing = map[string]bool{}
	}
	if s.reportRefreshing[key] {
		s.reportMu.Unlock()
		return
	}
	s.reportRefreshing[key] = true
	s.reportMu.Unlock()
	go func() {
		defer func() {
			s.reportMu.Lock()
			delete(s.reportRefreshing, key)
			s.reportMu.Unlock()
		}()
		if _, err := s.fetchReport(context.Background(), key, ch, rangeKey); err != nil {
			log.Printf("laporan: refresh latar channel %d rentang %s gagal: %v", ch.ID, rangeKey, err)
		}
	}()
}

// StartReportPrewarm memanaskan cache Laporan rentang bawaan (28 hari)
// untuk semua channel terhubung di latar, berurutan, agar buka pertama
// dan ganti channel sesudah server start/deploy tidak menunggu
// panggilan Google. Kegagalan per channel hanya dicatat; halaman
// tetap mengambil sendiri saat dibuka.
func (s *Server) StartReportPrewarm(ctx context.Context) {
	go func() {
		channels, err := s.store.ListChannels(ctx)
		if err != nil {
			log.Printf("laporan: prewarm gagal membaca channel: %v", err)
			return
		}
		for _, ch := range channels {
			if ctx.Err() != nil {
				return
			}
			if ch.Status != "terhubung" {
				continue
			}
			if _, err := s.reportData(ctx, ch, "28", false); err != nil {
				log.Printf("laporan: prewarm channel %d gagal: %v", ch.ID, err)
			}
		}
	}()
}

// fetchReport mengambil laporan dari Google dan menyimpannya ke cache.
func (s *Server) fetchReport(ctx context.Context, key string, ch store.Channel, rangeKey string) (reportBundle, error) {
	// 90 detik: sinkron reach pertama bisa mengunduh historical
	// 30 laporan harian sekaligus.
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	token, err := s.accessTokenFor(ctx, secretbox.ContextChannelRefreshToken,
		ch.RefreshTokenEnc, googleapi.UploadScopes)
	if err != nil {
		return reportBundle{}, err
	}
	now := s.nowTime()
	start, end := reportRange(rangeKey, now)
	s28, e28 := reportRange("28", now)
	// Semua panggilan Google yang tidak saling tergantung jalan
	// paralel: halaman menunggu yang paling lambat saja, bukan
	// jumlah semuanya.
	var wg sync.WaitGroup
	var videos []googleapi.VideoInfo
	var videosErr, metricsErr error
	var metrics map[string]googleapi.VideoMetrics
	bundle := reportBundle{fetchedAt: now, reachState: reachWaiting}
	wg.Add(6)
	go func() {
		defer wg.Done()
		videos, videosErr = s.google.ListChannelVideos(ctx, token, ch.YouTubeChannelID)
	}()
	go func() {
		defer wg.Done()
		// Total subscriber: konteks header. Gagal = header
		// disembunyikan, laporan tetap jalan.
		if total, hidden, err := s.google.ChannelSubscriberCount(ctx, token, ch.YouTubeChannelID); err == nil {
			bundle.subsTotal, bundle.subsHidden, bundle.subsKnown = total, hidden, true
		}
	}()
	go func() {
		defer wg.Done()
		metrics, metricsErr = s.google.AnalyticsPerVideo(ctx, token, ch.YouTubeChannelID, start, end)
	}()
	go func() {
		defer wg.Done()
		// Sumber traffic: pelengkap, kegagalannya tidak
		// menggagalkan laporan utama.
		if traffic, err := s.google.TrafficPerVideo(ctx, token, ch.YouTubeChannelID, start, end); err == nil {
			bundle.traffic = traffic
		}
	}()
	go func() {
		defer wg.Done()
		if delta, err := s.google.SubscriberChange(ctx, token, ch.YouTubeChannelID, s28, e28); err == nil {
			bundle.subsDelta, bundle.subsDeltaKnown = delta, true
		}
	}()
	go func() {
		defer wg.Done()
		// Job impressions dipastikan inline (satu panggilan)
		// agar catatan 48 jam akurat; unduhan CSV-nya di latar.
		job, _, err := s.google.EnsureReachJob(ctx, token)
		switch {
		case err == nil:
			bundle.reachJob = job
		case googleapi.IsAnalyticsUnavailable(err):
			bundle.reachState = reachUnavailable
		default:
			bundle.reachState = reachError
		}
	}()
	wg.Wait()
	if videosErr != nil {
		return reportBundle{}, videosErr
	}
	bundle.videos = videos
	switch {
	case metricsErr == nil:
		bundle.metrics = metrics
		bundle.analytics = true
	case googleapi.IsAnalyticsUnavailable(metricsErr):
		bundle.metrics = map[string]googleapi.VideoMetrics{}
	default:
		return reportBundle{}, metricsErr
	}
	if bundle.analytics {
		// Sinkron impressions di latar: halaman tampil dari data
		// tersimpan, unduhan CSV menyusul tanpa menahan halaman.
		s.syncReachBackground(token, ch)
	}
	// Agregat reach dari SQLite (data lama tetap tampil walau
	// sinkron barusan gagal / izin belum aktif).
	if agg, err := s.store.ReachAggregates(ctx, ch.YouTubeChannelID,
		start.Format("2006-01-02"), end.Format("2006-01-02")); err == nil {
		bundle.reach = agg
	}
	if bundle.reachState == reachWaiting {
		if has, err := s.store.ReachHasData(ctx, ch.YouTubeChannelID); err == nil && has {
			bundle.reachState = reachReady
		}
	}
	s.reportMu.Lock()
	if s.reportCache == nil {
		s.reportCache = map[string]reportBundle{}
	}
	s.reportCache[key] = bundle
	s.reportMu.Unlock()
	return bundle, nil
}

// maxReachDownloads membatasi unduhan CSV per sinkronisasi:
// historical 30 hari + beberapa hari terbaru cukup sekali jalan.
const maxReachDownloads = 40

// syncReachBackground menjalankan syncReach di goroutine latar,
// satu per channel; panggilan berikutnya selagi jalan dilewati.
func (s *Server) syncReachBackground(token string, ch store.Channel) {
	s.reportMu.Lock()
	if s.reachSyncing == nil {
		s.reachSyncing = map[int64]bool{}
	}
	if s.reachSyncing[ch.ID] {
		s.reportMu.Unlock()
		return
	}
	s.reachSyncing[ch.ID] = true
	s.reportMu.Unlock()
	go func() {
		defer func() {
			s.reportMu.Lock()
			delete(s.reachSyncing, ch.ID)
			s.reportMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		state, _ := s.syncReach(ctx, token, ch)
		log.Printf("syncReach %s selesai di latar: %s", ch.Title, state)
	}()
}

// syncReach memastikan job Reporting API ada lalu mengunduh laporan
// reach yang belum diproses ke SQLite. Mengembalikan keadaan untuk
// catatan panel; kegagalan tidak menggagalkan Laporan.
func (s *Server) syncReach(ctx context.Context, token string, ch store.Channel) (string, googleapi.ReachJob) {
	job, created, err := s.google.EnsureReachJob(ctx, token)
	if err != nil {
		if googleapi.IsAnalyticsUnavailable(err) {
			return reachUnavailable, job
		}
		return reachError, job
	}
	if created {
		// Job baru: laporan pertama maks 48 jam, historical
		// 30 hari menyusul. Belum ada yang bisa diunduh.
		return reachWaiting, job
	}
	reports, err := s.google.ListReachReports(ctx, token, job.ID)
	if err != nil {
		if googleapi.IsAnalyticsUnavailable(err) {
			return reachUnavailable, job
		}
		return reachError, job
	}
	// Periode sama bisa muncul dua kali (backfill): yang createTime
	// paling baru yang diproses, yang lama dilewati.
	latest := map[string]googleapi.ReachReport{}
	for _, rep := range reports {
		key := rep.StartTime.Format(time.RFC3339) + "|" + rep.EndTime.Format(time.RFC3339)
		if old, ok := latest[key]; !ok || rep.CreateTime.After(old.CreateTime) {
			latest[key] = rep
		}
	}
	pending := make([]googleapi.ReachReport, 0, len(latest))
	for _, rep := range latest {
		done, err := s.store.ReachReportProcessed(ctx, rep.ID)
		if err == nil && !done {
			pending = append(pending, rep)
		}
	}
	// Terbaru dulu agar data paling segar masuk lebih dulu bila
	// batas unduhan tercapai.
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].StartTime.After(pending[j].StartTime)
	})
	downloaded := 0
	for _, rep := range pending {
		if downloaded >= maxReachDownloads {
			break
		}
		rows, err := s.google.DownloadReachReport(ctx, token, rep.DownloadURL)
		if err != nil {
			log.Printf("syncReach %s: unduh laporan %s gagal: %v", ch.Title, rep.ID, err)
			return reachError, job
		}
		if len(rows) == 0 {
			log.Printf("syncReach %s: laporan %s periode %s berisi 0 baris", ch.Title, rep.ID, rep.StartTime.Format("2006-01-02"))
		}
		days := make([]store.ReachDay, 0, len(rows))
		for _, row := range rows {
			days = append(days, store.ReachDay{
				VideoID: row.VideoID, Date: row.Date,
				Impressions: row.Impressions, Clicks: row.Clicks,
			})
		}
		if err := s.store.SaveReachReport(ctx, ch.YouTubeChannelID, rep.ID,
			rep.StartTime, rep.EndTime, rep.CreateTime, days); err != nil {
			return reachError, job
		}
		downloaded++
	}
	if has, err := s.store.ReachHasData(ctx, ch.YouTubeChannelID); err == nil && has {
		return reachReady, job
	}
	return reachWaiting, job
}

func reachNote(state string, job googleapi.ReachJob, now time.Time) string {
	switch state {
	case reachWaiting:
		if !job.ExpireTime.IsZero() && !job.ExpireTime.After(now) {
			return fmt.Sprintf("Impressions dan CTR belum bisa diambil: job YouTube Reporting API channel ini kedaluwarsa %s, jadi Google tidak lagi membuat laporan untuk job itu.", formatWaktu(job.ExpireTime))
		}
		if !job.CreateTime.IsZero() {
			deadline := job.CreateTime.Add(48 * time.Hour)
			if now.Before(deadline) {
				return fmt.Sprintf("Impressions dan CTR menunggu laporan pertama YouTube Reporting API. Job dibuat %s; laporan pertama siap maks %s, data 30 hari ke belakang menyusul bertahap.", formatWaktu(job.CreateTime), formatWaktu(deadline))
			}
			return fmt.Sprintf("Impressions dan CTR belum masuk padahal job YouTube Reporting API sudah dibuat %s, lebih dari 48 jam lalu. Google belum menerbitkan laporan untuk job itu; instalasi ulang AwanPlod tidak mengulang jam 48 jamnya.", formatWaktu(job.CreateTime))
		}
		return "Impressions dan CTR menunggu laporan pertama YouTube Reporting API: siap maks 48 jam sesudah job dibuat, data 30 hari ke belakang menyusul bertahap."
	case reachUnavailable:
		return "Impressions dan CTR belum bisa diambil: admin perlu mengaktifkan YouTube Reporting API di Google Cloud project AwanPlod (Pengaturan, Panduan Google Cloud), lalu buka Laporan lagi. Izin channel tidak perlu ditautkan ulang untuk ini."
	case reachError:
		return "Sinkronisasi impressions terakhir gagal; angka yang tampil adalah data tersimpan terakhir. Coba Muat Ulang."
	}
	return ""
}

func subsLine(bundle reportBundle) string {
	if !bundle.subsKnown {
		return ""
	}
	if bundle.subsHidden {
		return "Subscriber disembunyikan channel"
	}
	line := "Subscriber " + formatCount(bundle.subsTotal)
	if bundle.subsDeltaKnown {
		delta := bundle.subsDelta
		sign := "+"
		if delta < 0 {
			sign = "-"
			delta = -delta
		}
		line += " · 28 hari " + sign + formatCount(delta)
	}
	return line
}

// reportRange memetakan pilihan rentang ke tanggal inklusif.
// Data analytics telat 2-3 hari; endDate hari ini tetap aman karena
// Google mengembalikan yang sudah final saja.
func reportRange(rangeKey string, now time.Time) (start, end time.Time) {
	end = now
	switch rangeKey {
	case "7":
		return now.AddDate(0, 0, -6), end
	case "90":
		return now.AddDate(0, 0, -89), end
	case "semua":
		return time.Date(2005, 1, 1, 0, 0, 0, 0, time.UTC), end
	default: // 28
		return now.AddDate(0, 0, -27), end
	}
}

type reportEntry struct {
	video   googleapi.VideoInfo
	metrics googleapi.VideoMetrics
	has     bool
	reach   store.ReachAggregate
}

// buildReportRows menyusun baris performa: video yang sudah tayang,
// default urut terbaru, filter cari judul, sort views/watchtime/persen.
// Video tanpa data analytics tetap tampil (angka Data API / dash).
func buildReportRows(bundle reportBundle, sortKey, search string, now time.Time) []reportRow {
	var entries []reportEntry
	for _, v := range bundle.videos {
		if isScheduled(v, now) || v.Privacy == "private" {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(v.Title), strings.ToLower(search)) {
			continue
		}
		m, has := bundle.metrics[v.ID]
		entries = append(entries, reportEntry{video: v, metrics: m, has: has, reach: bundle.reach[v.ID]})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		switch sortKey {
		case "views":
			return entries[i].metrics.Views > entries[j].metrics.Views
		case "watchtime":
			return entries[i].metrics.EstimatedMinutesWatch > entries[j].metrics.EstimatedMinutesWatch
		case "persen":
			return entries[i].metrics.AverageViewPercentage > entries[j].metrics.AverageViewPercentage
		case "impressions":
			return entries[i].reach.Impressions > entries[j].reach.Impressions
		case "ctr":
			return ctrOf(entries[i].reach) > ctrOf(entries[j].reach)
		default: // terbaru
			return entries[i].video.PublishedAt.After(entries[j].video.PublishedAt)
		}
	})
	rows := make([]reportRow, 0, len(entries))
	for _, e := range entries {
		row := reportRow{
			Title:       e.video.Title,
			URL:         "https://www.youtube.com/watch?v=" + e.video.ID,
			PublishedAt: e.video.PublishedAt.UTC().Format(time.RFC3339),
			Views:       formatCount(e.video.ViewCount),
			Likes:       formatCount(e.video.LikeCount),
			WatchHours:  "-",
			AvgDuration: "-",
			AvgPercent:  "-",
			Subs:        "-",
			Traffic:     trafficLabel(bundle.traffic[e.video.ID]),
			Restriction: restrictionLabel(e.video),
		}
		switch bundle.reachState {
		case reachReady:
			row.Impressions = formatCount(e.reach.Impressions)
			if e.reach.Impressions > 0 {
				row.CTR = fmt.Sprintf("%.1f%%", ctrOf(e.reach)*100)
			} else {
				row.CTR = "-"
			}
		case reachWaiting:
			row.Impressions = "menunggu data"
			row.CTR = "-"
		default:
			row.Impressions = "-"
			row.CTR = "-"
		}
		if bundle.analytics {
			// Rentang dipilih: angka analytics rentang itu, bukan
			// seumur video. Video tanpa baris analytics = 0.
			row.Views = formatCount(e.metrics.Views)
			row.Likes = formatCount(e.metrics.Likes)
			if e.has {
				row.WatchHours = formatWatchHours(e.metrics.EstimatedMinutesWatch)
				row.AvgDuration = formatDuration(e.metrics.AverageViewDuration)
				row.AvgPercent = fmt.Sprintf("%.1f%%", e.metrics.AverageViewPercentage)
				row.Subs = formatCount(e.metrics.SubscribersGained)
			} else {
				row.WatchHours = "0"
				row.AvgDuration = "0:00"
				row.AvgPercent = "0.0%"
				row.Subs = "0"
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func isScheduled(v googleapi.VideoInfo, now time.Time) bool {
	return v.Privacy == "private" && !v.PublishAt.IsZero() && v.PublishAt.After(now)
}

// buildStockRows: video terjadwal urut jadwal terdekat.
func buildStockRows(videos []googleapi.VideoInfo, now time.Time) []stockRow {
	var stock []googleapi.VideoInfo
	for _, v := range videos {
		if isScheduled(v, now) {
			stock = append(stock, v)
		}
	}
	sort.Slice(stock, func(i, j int) bool { return stock[i].PublishAt.Before(stock[j].PublishAt) })
	rows := make([]stockRow, 0, len(stock))
	for _, v := range stock {
		rows = append(rows, stockRow{
			Title:     v.Title,
			URL:       "https://www.youtube.com/watch?v=" + v.ID,
			PublishAt: v.PublishAt.UTC().Format(time.RFC3339),
		})
	}
	return rows
}

// formatCount: 1234567 menjadi 1.234.567.
func formatCount(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	parts = append([]string{s}, parts...)
	out := strings.Join(parts, ".")
	if neg {
		out = "-" + out
	}
	return out
}

func formatWatchHours(minutes int64) string {
	hours := float64(minutes) / 60
	if hours < 10 {
		return fmt.Sprintf("%.1f", hours)
	}
	return formatCount(int64(hours + 0.5))
}

// ctrOf adalah CTR agregat tertimbang impressions; video tanpa
// impressions CTR-nya 0 dan kalah dari yang punya data saat sort.
func ctrOf(reach store.ReachAggregate) float64 {
	if reach.Impressions <= 0 {
		return 0
	}
	return reach.Clicks / float64(reach.Impressions)
}

var trafficLabels = map[string]string{
	"BROWSE":        "Beranda",
	"SUGGESTED":     "Disarankan",
	"SEARCH":        "Pencarian",
	"EXTERNAL":      "Eksternal",
	"PLAYLIST":      "Playlist",
	"SUBSCRIBED":    "Subscription",
	"SHORTS":        "Shorts",
	"CHANNEL":       "Channel",
	"NOTIFICATION":  "Notifikasi",
	"END_SCREEN":    "End screen",
	"VIDEO_REMIXES": "Remix",
	"ADVERTISING":   "Iklan",
	"OTHER":         "Lainnya",
	"NO_LINK_OTHER": "Lainnya",
	"RELATED_VIDEO": "Disarankan",
	"YT_SEARCH":     "Pencarian",
	"YT_CHANNEL":    "Channel",
	"YT_OTHER_PAGE": "Halaman YouTube lain",
	"SUBSCRIBER":    "Subscription",
	"HASHTAG":       "Hashtag",
	"SOUND_PAGE":    "Halaman suara",
	"PRODUCT_PAGE":  "Halaman produk",
	"LIVE_REDIRECT": "Live redirect",
	"CAMPAIGN_CARD": "Kartu kampanye",
	"END_VIDEO":     "Akhir video",
	"ANNOTATION":    "Anotasi",
	"PROMOTED":      "Promosi",
	"GOOGLE_SEARCH": "Google Search",
	"VIRAL":         "Viral",
	"EMBEDDED":      "Embed",
}

// trafficLabel merangkum dua sumber traffic teratas beserta porsi
// views-nya, mis. "Beranda 62% · Pencarian 21%".
func trafficLabel(sources []googleapi.TrafficSource) string {
	if len(sources) == 0 {
		return "-"
	}
	sorted := append([]googleapi.TrafficSource{}, sources...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Views > sorted[j].Views })
	var total int64
	for _, s := range sorted {
		total += s.Views
	}
	if total <= 0 {
		return "-"
	}
	var parts []string
	for _, s := range sorted[:min(2, len(sorted))] {
		label := trafficLabels[s.Source]
		if label == "" {
			label = s.Source
		}
		parts = append(parts, fmt.Sprintf("%s %.0f%%", label, float64(s.Views)/float64(total)*100))
	}
	return strings.Join(parts, " · ")
}

// restrictionLabel menerjemahkan restriksi yang Data API laporkan.
// Normal tampil "—": itu berarti API tidak melaporkan restriksi,
// BUKAN jaminan bebas klaim Content ID (klaim non-blokir tidak
// terlihat via API untuk channel biasa).
func restrictionLabel(v googleapi.VideoInfo) string {
	var parts []string
	switch v.UploadStatus {
	case "rejected":
		parts = append(parts, "Ditolak"+reasonSuffix(v.RejectionReason))
	case "failed":
		parts = append(parts, "Gagal"+reasonSuffix(v.FailureReason))
	case "deleted":
		parts = append(parts, "Dihapus")
	}
	if len(v.RegionBlocked) > 0 {
		parts = append(parts, fmt.Sprintf("Diblokir di %d negara", len(v.RegionBlocked)))
	}
	if len(v.RegionAllowed) > 0 {
		parts = append(parts, fmt.Sprintf("Hanya %d negara", len(v.RegionAllowed)))
	}
	if v.AgeRestricted {
		parts = append(parts, "Batasan umur")
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " · ")
}

func reasonSuffix(reason string) string {
	switch reason {
	case "":
		return ""
	case "copyright":
		return ": copyright"
	case "duplicate":
		return ": duplikat"
	case "inappropriate":
		return ": tidak pantas"
	case "termsOfUse":
		return ": pelanggaran ketentuan"
	case "trademark":
		return ": merek dagang"
	case "legal":
		return ": hukum"
	case "claim":
		return ": klaim"
	default:
		return ": " + reason
	}
}

func formatDuration(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}
