package googleapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// VideoInfo adalah satu video channel dari YouTube Data API:
// identitas, status tayang/jadwal, dan statistik seumur video.
type VideoInfo struct {
	ID          string
	Title       string
	PublishedAt time.Time // waktu tayang publik (snippet.publishedAt)
	Privacy     string    // public, unlisted, private
	PublishAt   time.Time // jadwal tayang; nol bila tidak terjadwal
	ViewCount   int64     // seumur video, dari statistics
	LikeCount   int64
	// Restriksi dari Data API. Klaim Content ID yang tidak memblokir
	// TIDAK tersedia untuk channel biasa (wilayah content owner),
	// jadi field ini hanya yang API benar-benar katakan.
	UploadStatus    string   // processed, rejected, failed, ...
	FailureReason   string   // mis. copyright, duplicate
	RejectionReason string   // mis. copyright, inappropriate
	RegionBlocked   []string // kode negara tempat video diblokir
	RegionAllowed   []string // bila ada, video hanya boleh di negara ini
	AgeRestricted   bool     // contentRating.ytRating = ytAgeRestricted
	LicensedContent bool
}

// VideoMetrics adalah performa satu video dari YouTube Analytics API
// pada rentang tanggal yang diminta.
type VideoMetrics struct {
	Views                 int64
	EstimatedMinutesWatch int64
	AverageViewDuration   int64 // detik per view
	AverageViewPercentage float64
	SubscribersGained     int64
	Likes                 int64
}

// maxReportVideos membatasi daftar video laporan: 200 video terbaru
// channel. Channel dengan video lebih banyak tetap terbaca yang
// terbaru, sesuai kebutuhan laporan harian.
const maxReportVideos = 200

// ListChannelVideos mengambil video channel (terbaru dulu dari
// playlist uploads) sampai maxReportVideos: channels.list
// contentDetails untuk playlist uploads, playlistItems.list untuk
// ID-nya, lalu videos.list per 50 untuk snippet/status/statistics.
func (c *Client) ListChannelVideos(ctx context.Context, accessToken, channelID string) ([]VideoInfo, error) {
	q := url.Values{"part": {"contentDetails"}, "id": {channelID}}
	var chPayload struct {
		Items []struct {
			ContentDetails struct {
				RelatedPlaylists struct {
					Uploads string `json:"uploads"`
				} `json:"relatedPlaylists"`
			} `json:"contentDetails"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, c.youtubeBaseURL()+"/channels?"+q.Encode(), accessToken, &chPayload); err != nil {
		return nil, err
	}
	if len(chPayload.Items) == 0 || chPayload.Items[0].ContentDetails.RelatedPlaylists.Uploads == "" {
		return nil, &Error{Code: "notFound", Status: http.StatusNotFound, Message: humanMessage("notFound", http.StatusNotFound)}
	}
	uploads := chPayload.Items[0].ContentDetails.RelatedPlaylists.Uploads

	var ids []string
	pageToken := ""
	for len(ids) < maxReportVideos {
		pq := url.Values{
			"part":       {"contentDetails"},
			"playlistId": {uploads},
			"maxResults": {"50"},
		}
		if pageToken != "" {
			pq.Set("pageToken", pageToken)
		}
		var payload struct {
			NextPageToken string `json:"nextPageToken"`
			Items         []struct {
				ContentDetails struct {
					VideoID string `json:"videoId"`
				} `json:"contentDetails"`
			} `json:"items"`
		}
		if err := c.getJSON(ctx, c.youtubeBaseURL()+"/playlistItems?"+pq.Encode(), accessToken, &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Items {
			if item.ContentDetails.VideoID != "" && len(ids) < maxReportVideos {
				ids = append(ids, item.ContentDetails.VideoID)
			}
		}
		if payload.NextPageToken == "" {
			break
		}
		pageToken = payload.NextPageToken
	}
	if len(ids) == 0 {
		return nil, nil
	}

	byID := make(map[string]VideoInfo, len(ids))
	for start := 0; start < len(ids); start += 50 {
		end := start + 50
		if end > len(ids) {
			end = len(ids)
		}
		vq := url.Values{
			"part": {"snippet,status,statistics,contentDetails"},
			"id":   {strings.Join(ids[start:end], ",")},
		}
		var payload struct {
			Items []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title       string    `json:"title"`
					PublishedAt time.Time `json:"publishedAt"`
				} `json:"snippet"`
				Status struct {
					PrivacyStatus   string    `json:"privacyStatus"`
					PublishAt       time.Time `json:"publishAt"`
					UploadStatus    string    `json:"uploadStatus"`
					FailureReason   string    `json:"failureReason"`
					RejectionReason string    `json:"rejectionReason"`
				} `json:"status"`
				ContentDetails struct {
					LicensedContent   bool `json:"licensedContent"`
					RegionRestriction struct {
						Allowed []string `json:"allowed"`
						Blocked []string `json:"blocked"`
					} `json:"regionRestriction"`
					ContentRating struct {
						YTRating string `json:"ytRating"`
					} `json:"contentRating"`
				} `json:"contentDetails"`
				Statistics struct {
					ViewCount string `json:"viewCount"`
					LikeCount string `json:"likeCount"`
				} `json:"statistics"`
			} `json:"items"`
		}
		if err := c.getJSON(ctx, c.youtubeBaseURL()+"/videos?"+vq.Encode(), accessToken, &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Items {
			if item.ID == "" {
				continue
			}
			byID[item.ID] = VideoInfo{
				ID:              item.ID,
				Title:           item.Snippet.Title,
				PublishedAt:     item.Snippet.PublishedAt,
				Privacy:         item.Status.PrivacyStatus,
				PublishAt:       item.Status.PublishAt,
				ViewCount:       parseCount(item.Statistics.ViewCount),
				LikeCount:       parseCount(item.Statistics.LikeCount),
				UploadStatus:    item.Status.UploadStatus,
				FailureReason:   item.Status.FailureReason,
				RejectionReason: item.Status.RejectionReason,
				RegionBlocked:   item.ContentDetails.RegionRestriction.Blocked,
				RegionAllowed:   item.ContentDetails.RegionRestriction.Allowed,
				AgeRestricted:   item.ContentDetails.ContentRating.YTRating == "ytAgeRestricted",
				LicensedContent: item.ContentDetails.LicensedContent,
			}
		}
	}
	// Urutan playlist uploads (terbaru dulu) dipertahankan; video yang
	// hilang dari videos.list (dihapus) dilewati.
	videos := make([]VideoInfo, 0, len(ids))
	for _, id := range ids {
		if v, ok := byID[id]; ok {
			videos = append(videos, v)
		}
	}
	return videos, nil
}

func parseCount(raw string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// AnalyticsPerVideo mengambil performa per video dari YouTube
// Analytics API v2 (reports.query dimensions=video) pada rentang
// tanggal inklusif. Hasil dipetakan per video ID; video tanpa baris
// analytics (baru tayang, data telat 2-3 hari) tidak ada di peta.
func (c *Client) AnalyticsPerVideo(ctx context.Context, accessToken, channelID string, start, end time.Time) (map[string]VideoMetrics, error) {
	q := url.Values{
		"ids":        {"channel==" + channelID},
		"startDate":  {start.Format("2006-01-02")},
		"endDate":    {end.Format("2006-01-02")},
		"dimensions": {"video"},
		"metrics":    {"views,estimatedMinutesWatched,averageViewDuration,averageViewPercentage,subscribersGained,likes"},
		"maxResults": {"200"},
		"sort":       {"-views"},
	}
	var payload struct {
		ColumnHeaders []struct {
			Name string `json:"name"`
		} `json:"columnHeaders"`
		Rows [][]any `json:"rows"`
	}
	if err := c.getJSON(ctx, c.analyticsBaseURL()+"/reports?"+q.Encode(), accessToken, &payload); err != nil {
		return nil, err
	}
	col := make(map[string]int, len(payload.ColumnHeaders))
	for i, h := range payload.ColumnHeaders {
		col[h.Name] = i
	}
	out := make(map[string]VideoMetrics, len(payload.Rows))
	for _, row := range payload.Rows {
		id := cellString(row, col, "video")
		if id == "" {
			continue
		}
		out[id] = VideoMetrics{
			Views:                 cellInt(row, col, "views"),
			EstimatedMinutesWatch: cellInt(row, col, "estimatedMinutesWatched"),
			AverageViewDuration:   cellInt(row, col, "averageViewDuration"),
			AverageViewPercentage: cellFloat(row, col, "averageViewPercentage"),
			SubscribersGained:     cellInt(row, col, "subscribersGained"),
			Likes:                 cellInt(row, col, "likes"),
		}
	}
	return out, nil
}

func cell(row []any, col map[string]int, name string) any {
	i, ok := col[name]
	if !ok || i >= len(row) {
		return nil
	}
	return row[i]
}

func cellString(row []any, col map[string]int, name string) string {
	s, _ := cell(row, col, name).(string)
	return s
}

func cellFloat(row []any, col map[string]int, name string) float64 {
	switch v := cell(row, col, name).(type) {
	case float64:
		return v
	case string:
		f, _ := strconv.ParseFloat(v, 64)
		return f
	}
	return 0
}

func cellInt(row []any, col map[string]int, name string) int64 {
	return int64(cellFloat(row, col, name))
}

// ChannelSubscriberCount mengambil total subscriber channel
// (channels.list statistics). hidden=true bila channel menyembunyikan
// jumlah subscriber; totalnya lalu tidak bermakna.
func (c *Client) ChannelSubscriberCount(ctx context.Context, accessToken, channelID string) (total int64, hidden bool, err error) {
	q := url.Values{"part": {"statistics"}, "id": {channelID}}
	var payload struct {
		Items []struct {
			Statistics struct {
				SubscriberCount       string `json:"subscriberCount"`
				HiddenSubscriberCount bool   `json:"hiddenSubscriberCount"`
			} `json:"statistics"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, c.youtubeBaseURL()+"/channels?"+q.Encode(), accessToken, &payload); err != nil {
		return 0, false, err
	}
	if len(payload.Items) == 0 {
		return 0, false, &Error{Code: "notFound", Status: http.StatusNotFound, Message: humanMessage("notFound", http.StatusNotFound)}
	}
	st := payload.Items[0].Statistics
	return parseCount(st.SubscriberCount), st.HiddenSubscriberCount, nil
}

// SubscriberChange mengambil perubahan subscriber channel pada
// rentang tanggal (gained - lost, channel-level tanpa dimensi).
func (c *Client) SubscriberChange(ctx context.Context, accessToken, channelID string, start, end time.Time) (int64, error) {
	q := url.Values{
		"ids":       {"channel==" + channelID},
		"startDate": {start.Format("2006-01-02")},
		"endDate":   {end.Format("2006-01-02")},
		"metrics":   {"subscribersGained,subscribersLost"},
	}
	var payload struct {
		ColumnHeaders []struct {
			Name string `json:"name"`
		} `json:"columnHeaders"`
		Rows [][]any `json:"rows"`
	}
	if err := c.getJSON(ctx, c.analyticsBaseURL()+"/reports?"+q.Encode(), accessToken, &payload); err != nil {
		return 0, err
	}
	col := make(map[string]int, len(payload.ColumnHeaders))
	for i, h := range payload.ColumnHeaders {
		col[h.Name] = i
	}
	if len(payload.Rows) == 0 {
		return 0, nil
	}
	return cellInt(payload.Rows[0], col, "subscribersGained") -
		cellInt(payload.Rows[0], col, "subscribersLost"), nil
}

// TrafficSource adalah views satu sumber traffic untuk satu video.
type TrafficSource struct {
	Source string // nilai insightTrafficSourceType, mis. BROWSE
	Views  int64
}

// TrafficPerVideo mengambil views per sumber traffic per video
// (dimensions=video,insightTrafficSourceType) pada rentang tanggal.
// Satu query untuk semua video channel; pemanggil mengambil top-2.
func (c *Client) TrafficPerVideo(ctx context.Context, accessToken, channelID string, start, end time.Time) (map[string][]TrafficSource, error) {
	q := url.Values{
		"ids":        {"channel==" + channelID},
		"startDate":  {start.Format("2006-01-02")},
		"endDate":    {end.Format("2006-01-02")},
		"dimensions": {"video,insightTrafficSourceType"},
		"metrics":    {"views"},
		"maxResults": {"10000"},
		"sort":       {"-views"},
	}
	var payload struct {
		ColumnHeaders []struct {
			Name string `json:"name"`
		} `json:"columnHeaders"`
		Rows [][]any `json:"rows"`
	}
	if err := c.getJSON(ctx, c.analyticsBaseURL()+"/reports?"+q.Encode(), accessToken, &payload); err != nil {
		return nil, err
	}
	col := make(map[string]int, len(payload.ColumnHeaders))
	for i, h := range payload.ColumnHeaders {
		col[h.Name] = i
	}
	out := map[string][]TrafficSource{}
	for _, row := range payload.Rows {
		id := cellString(row, col, "video")
		src := cellString(row, col, "insightTrafficSourceType")
		if id == "" || src == "" {
			continue
		}
		out[id] = append(out[id], TrafficSource{Source: src, Views: cellInt(row, col, "views")})
	}
	return out, nil
}

// IsAnalyticsUnavailable melaporkan penolakan Analytics API yang
// berarti izin analytics belum ada pada token (channel ditautkan
// sebelum scope analytics) atau API-nya belum diaktifkan di project.
// Pemanggil menampilkan pesan tautkan ulang / aktifkan API, bukan
// menganggap channel rusak.
func IsAnalyticsUnavailable(err error) bool {
	switch CodeOf(err) {
	case "insufficient_scope", "insufficientPermissions", "forbidden",
		"accessNotConfigured", "SERVICE_DISABLED":
		return true
	}
	return StatusOf(err) == http.StatusForbidden
}
