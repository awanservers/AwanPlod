package googleapi

import (
	"context"
	"encoding/csv"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ReachReportType adalah laporan harian impressions + CTR thumbnail
// per video. Metrik ini tidak ada di Analytics API reports.query;
// hanya YouTube Reporting API (CSV harian) yang menyediakannya.
const ReachReportType = "channel_reach_basic_a1"

// maxReachCSVBytes membatasi unduhan CSV reach satu hari.
const maxReachCSVBytes = 32 << 20

// ReachJob adalah job Reporting API impressions/CTR milik channel.
// CreateTime/ExpireTime dipakai panel agar status menunggu tidak
// menebak-nebak: job lama yang sudah ada dipakai lagi sesudah
// instalasi ulang, jadi jam 48 jam tidak mulai dari setup ulang.
type ReachJob struct {
	ID         string
	CreateTime time.Time
	ExpireTime time.Time // nol bila job masih aktif tanpa tanggal kedaluwarsa
}

// ReachReport adalah satu file laporan harian yang siap diunduh.
type ReachReport struct {
	ID          string
	StartTime   time.Time // awal periode data (inklusif)
	EndTime     time.Time // akhir periode data (eksklusif)
	CreateTime  time.Time // kapan file dibuat; backfill lebih baru menggantikan periode sama
	DownloadURL string
}

// ReachRow adalah satu baris CSV reach: impressions + CTR satu video
// pada satu tanggal. Clicks diturunkan impressions*CTR agar agregasi
// CTR antarhari tertimbang impressions, bukan rata-rata CTR harian.
type ReachRow struct {
	Date        string // YYYY-MM-DD
	VideoID     string
	Impressions int64
	Clicks      float64
}

// EnsureReachJob memastikan job laporan reach ada untuk channel akun
// token ini; membuat satu bila belum ada. created=true berarti job
// baru dibuat: laporan pertama siap maks 48 jam, historical 30 hari
// menyusul bertahap.
func (c *Client) EnsureReachJob(ctx context.Context, accessToken string) (job ReachJob, created bool, err error) {
	var payload struct {
		Jobs []struct {
			ID           string    `json:"id"`
			ReportTypeID string    `json:"reportTypeId"`
			CreateTime   time.Time `json:"createTime"`
			ExpireTime   time.Time `json:"expireTime"`
		} `json:"jobs"`
		NextPageToken string `json:"nextPageToken"`
	}
	pageToken := ""
	for {
		q := url.Values{}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		u := c.reportingBaseURL() + "/jobs"
		if len(q) > 0 {
			u += "?" + q.Encode()
		}
		payload.Jobs = nil
		payload.NextPageToken = ""
		if err := c.getJSON(ctx, u, accessToken, &payload); err != nil {
			return ReachJob{}, false, err
		}
		for _, candidate := range payload.Jobs {
			if candidate.ReportTypeID != ReachReportType || candidate.ID == "" {
				continue
			}
			found := ReachJob{ID: candidate.ID, CreateTime: candidate.CreateTime, ExpireTime: candidate.ExpireTime}
			// Bila Google mengembalikan lebih dari satu job sejenis,
			// job aktif terbaru menang atas job lama/kedaluwarsa.
			if job.ID == "" || reachJobPreferred(found, job, time.Now()) {
				job = found
			}
		}
		if payload.NextPageToken == "" {
			break
		}
		pageToken = payload.NextPageToken
	}
	if job.ID != "" {
		return job, false, nil
	}
	var createdJob struct {
		ID         string    `json:"id"`
		CreateTime time.Time `json:"createTime"`
		ExpireTime time.Time `json:"expireTime"`
	}
	body := map[string]string{
		"reportTypeId": ReachReportType,
		"name":         "AwanPlod impressions CTR",
	}
	if err := c.postJSON(ctx, c.reportingBaseURL()+"/jobs", accessToken, body, &createdJob); err != nil {
		return ReachJob{}, false, err
	}
	if createdJob.ID == "" {
		return ReachJob{}, false, &Error{Message: "Respons Google tidak bisa dibaca. Coba lagi nanti."}
	}
	return ReachJob{ID: createdJob.ID, CreateTime: createdJob.CreateTime, ExpireTime: createdJob.ExpireTime}, true, nil
}

func reachJobPreferred(candidate, current ReachJob, now time.Time) bool {
	candidateExpired := !candidate.ExpireTime.IsZero() && !candidate.ExpireTime.After(now)
	currentExpired := !current.ExpireTime.IsZero() && !current.ExpireTime.After(now)
	if candidateExpired != currentExpired {
		return !candidateExpired
	}
	return candidate.CreateTime.After(current.CreateTime)
}

// ListReachReports mengambil daftar file laporan job ini (semua
// halaman). Pemanggil menyaring yang belum diproses.
func (c *Client) ListReachReports(ctx context.Context, accessToken, jobID string) ([]ReachReport, error) {
	var out []ReachReport
	pageToken := ""
	for {
		q := url.Values{}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		u := c.reportingBaseURL() + "/jobs/" + url.PathEscape(jobID) + "/reports"
		if len(q) > 0 {
			u += "?" + q.Encode()
		}
		var payload struct {
			Reports []struct {
				ID          string    `json:"id"`
				StartTime   time.Time `json:"startTime"`
				EndTime     time.Time `json:"endTime"`
				CreateTime  time.Time `json:"createTime"`
				DownloadURL string    `json:"downloadUrl"`
			} `json:"reports"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := c.getJSON(ctx, u, accessToken, &payload); err != nil {
			return nil, err
		}
		for _, rep := range payload.Reports {
			if rep.ID == "" || rep.DownloadURL == "" {
				continue
			}
			out = append(out, ReachReport{
				ID:          rep.ID,
				StartTime:   rep.StartTime,
				EndTime:     rep.EndTime,
				CreateTime:  rep.CreateTime,
				DownloadURL: rep.DownloadURL,
			})
		}
		if payload.NextPageToken == "" {
			break
		}
		pageToken = payload.NextPageToken
	}
	return out, nil
}

// DownloadReachReport mengunduh dan memparse CSV satu laporan reach.
// Kolom yang dipakai: date, video_id, video_thumbnail_impressions,
// video_thumbnail_impressions_ctr. CTR CSV berupa pecahan 0-1;
// nilai >1 diperlakukan persen (CTR tidak mungkin di atas 100%).
func (c *Client) DownloadReachReport(ctx context.Context, accessToken, downloadURL string) ([]ReachRow, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		return nil, parseGoogleError(resp.StatusCode, body, resp.Header)
	}
	return ParseReachCSV(io.LimitReader(resp.Body, maxReachCSVBytes))
}

// ParseReachCSV memparse CSV reach. Baris rusak dilewati; header
// tanpa kolom wajib adalah error agar format berubah tidak diam-diam
// menghasilkan angka nol.
func ParseReachCSV(r io.Reader) ([]ReachRow, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, &Error{Message: "Laporan impressions dari Google tidak bisa dibaca."}
	}
	col := make(map[string]int, len(header))
	for i, name := range header {
		col[strings.TrimSpace(strings.ToLower(name))] = i
	}
	for _, required := range []string{"date", "video_id", "video_thumbnail_impressions", "video_thumbnail_impressions_ctr"} {
		if _, ok := col[required]; !ok {
			return nil, &Error{Message: "Laporan impressions dari Google tidak bisa dibaca."}
		}
	}
	var rows []ReachRow
	for {
		record, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		get := func(name string) string {
			i := col[name]
			if i >= len(record) {
				return ""
			}
			return strings.TrimSpace(record[i])
		}
		date := get("date")
		videoID := get("video_id")
		if videoID == "" {
			continue
		}
		// Tanggal CSV bisa YYYY-MM-DD atau YYYYMMDD; normalkan.
		if len(date) == 8 {
			if t, err := time.Parse("20060102", date); err == nil {
				date = t.Format("2006-01-02")
			}
		}
		if len(date) != 10 {
			continue
		}
		if _, err := time.Parse("2006-01-02", date); err != nil {
			continue
		}
		impressions, err := strconv.ParseInt(get("video_thumbnail_impressions"), 10, 64)
		if err != nil {
			f, ferr := strconv.ParseFloat(get("video_thumbnail_impressions"), 64)
			if ferr != nil {
				continue
			}
			impressions = int64(f)
		}
		if impressions < 0 {
			impressions = 0
		}
		ctr, _ := strconv.ParseFloat(get("video_thumbnail_impressions_ctr"), 64)
		if ctr > 1 {
			ctr /= 100
		}
		if ctr < 0 {
			ctr = 0
		}
		rows = append(rows, ReachRow{
			Date:        date,
			VideoID:     videoID,
			Impressions: impressions,
			Clicks:      float64(impressions) * ctr,
		})
	}
	return rows, nil
}
