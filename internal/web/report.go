package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

// reportCacheTTL: hasil laporan per channel+rentang disimpan 30 menit
// agar membuka menu berulang tidak membakar kuota API. Tombol Muat
// Ulang (?segar=1) memaksa ambil baru.
const reportCacheTTL = 30 * time.Minute

type reportBundle struct {
	videos    []googleapi.VideoInfo
	metrics   map[string]googleapi.VideoMetrics
	analytics bool // false = izin analytics belum ada / API belum aktif
	fetchedAt time.Time
}

type reportRow struct {
	Title       string
	URL         string
	Published   string // tanggal tayang, zona browser via data-publish-at
	PublishedAt string // RFC3339 untuk data-publish-at
	Views       string
	WatchHours  string
	AvgDuration string
	AvgPercent  string
	Subs        string
	Likes       string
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
	case "terbaru", "views", "watchtime", "persen":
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
		if ok && s.nowTime().Sub(cached.fetchedAt) < reportCacheTTL {
			return cached, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	token, err := s.accessTokenFor(ctx, secretbox.ContextChannelRefreshToken,
		ch.RefreshTokenEnc, googleapi.UploadScopes)
	if err != nil {
		return reportBundle{}, err
	}
	videos, err := s.google.ListChannelVideos(ctx, token, ch.YouTubeChannelID)
	if err != nil {
		return reportBundle{}, err
	}
	now := s.nowTime()
	start, end := reportRange(rangeKey, now)
	bundle := reportBundle{videos: videos, fetchedAt: now}
	metrics, err := s.google.AnalyticsPerVideo(ctx, token, ch.YouTubeChannelID, start, end)
	switch {
	case err == nil:
		bundle.metrics = metrics
		bundle.analytics = true
	case googleapi.IsAnalyticsUnavailable(err):
		bundle.metrics = map[string]googleapi.VideoMetrics{}
	default:
		return reportBundle{}, err
	}
	s.reportMu.Lock()
	if s.reportCache == nil {
		s.reportCache = map[string]reportBundle{}
	}
	s.reportCache[key] = bundle
	s.reportMu.Unlock()
	return bundle, nil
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
		entries = append(entries, reportEntry{video: v, metrics: m, has: has})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		switch sortKey {
		case "views":
			return entries[i].metrics.Views > entries[j].metrics.Views
		case "watchtime":
			return entries[i].metrics.EstimatedMinutesWatch > entries[j].metrics.EstimatedMinutesWatch
		case "persen":
			return entries[i].metrics.AverageViewPercentage > entries[j].metrics.AverageViewPercentage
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

func formatDuration(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}
