package googleapi_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
)

func TestParseReachCSV(t *testing.T) {
	csvData := "date,channel_id,video_id,video_thumbnail_impressions,video_thumbnail_impressions_ctr\n" +
		"2026-12-20,UC1,v1,10000,0.093\n" +
		"20261220,UC1,v2,100,9.3\n" + // CTR persen dinormalkan
		"rusak,UC1,v3,10,0.1\n" +
		"2026-12-20,UC1,,10,0.1\n"
	rows, err := googleapi.ParseReachCSV(strings.NewReader(csvData))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Impressions != 10000 || rows[0].Clicks < 929.9 || rows[0].Clicks > 930.1 {
		t.Errorf("v1 = %+v, mau 10000 imp 930 klik", rows[0])
	}
	if rows[1].Date != "2026-12-20" {
		t.Errorf("tanggal YYYYMMDD tidak dinormalkan: %+v", rows[1])
	}
	if rows[1].Clicks < 9.29 || rows[1].Clicks > 9.31 {
		t.Errorf("v2 clicks = %v, mau 9.3", rows[1].Clicks)
	}
	if _, err := googleapi.ParseReachCSV(strings.NewReader("a,b,c\n1,2,3\n")); err == nil {
		t.Error("header tanpa kolom wajib harus error")
	}
}

// Job reach: belum ada dibuat, sudah ada dipakai lagi.
func TestEnsureReachJob(t *testing.T) {
	creates := 0
	exists := false
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/reporting/jobs" && r.Method == http.MethodGet:
			if exists {
				io.WriteString(w, `{"jobs":[
					{"id":"jobKedaluwarsa","reportTypeId":"channel_reach_basic_a1","createTime":"2025-01-01T00:00:00Z","expireTime":"2025-02-01T00:00:00Z"},
					{"id":"job1","reportTypeId":"channel_reach_basic_a1","createTime":"2026-12-20T04:48:00Z"}
				]}`)
			} else {
				io.WriteString(w, `{"jobs":[]}`)
			}
		case r.URL.Path == "/reporting/jobs" && r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "channel_reach_basic_a1") {
				t.Errorf("body jobs.create = %s", body)
			}
			creates++
			exists = true
			io.WriteString(w, `{"id":"job1","reportTypeId":"channel_reach_basic_a1","createTime":"2026-12-20T04:48:00Z"}`)
		case r.URL.Path == "/reporting/jobs/job1/reports":
			io.WriteString(w, `{"reports":[{"id":"rep1",
				"startTime":"2026-12-20T00:00:00Z","endTime":"2026-12-21T00:00:00Z",
				"createTime":"2026-12-21T08:00:00Z","downloadUrl":"https://example.com/rep1.csv"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client.ReportingBaseURL = client.YouTubeBaseURL[:len(client.YouTubeBaseURL)-len("/youtube")] + "/reporting"

	job, created, err := client.EnsureReachJob(context.Background(), "token")
	if err != nil || !created || job.ID != "job1" ||
		!job.CreateTime.Equal(time.Date(2026, 12, 20, 4, 48, 0, 0, time.UTC)) {
		t.Fatalf("buat job: %+v %v %v", job, created, err)
	}
	job, created, err = client.EnsureReachJob(context.Background(), "token")
	if err != nil || created || job.ID != "job1" || creates != 1 ||
		!job.CreateTime.Equal(time.Date(2026, 12, 20, 4, 48, 0, 0, time.UTC)) {
		t.Fatalf("job aktif ada harus dipakai lagi: %+v %v creates=%d err=%v", job, created, creates, err)
	}
	reports, err := client.ListReachReports(context.Background(), "token", job.ID)
	if err != nil || len(reports) != 1 || reports[0].ID != "rep1" ||
		!reports[0].StartTime.Equal(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("reports = %+v err=%v", reports, err)
	}
}

// Restriksi + subscriber + traffic + perubahan subscriber.
func TestRestriksiSubscriberTraffic(t *testing.T) {
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/youtube/channels":
			if r.URL.Query().Get("part") == "statistics" {
				io.WriteString(w, `{"items":[{"id":"UC1","statistics":{"subscriberCount":"54321","hiddenSubscriberCount":false}}]}`)
				return
			}
			io.WriteString(w, `{"items":[{"id":"UC1","contentDetails":{"relatedPlaylists":{"uploads":"UU1"}}}]}`)
		case "/youtube/playlistItems":
			io.WriteString(w, `{"items":[{"contentDetails":{"videoId":"v1"}},{"contentDetails":{"videoId":"v2"}}]}`)
		case "/youtube/videos":
			if !strings.Contains(r.URL.Query().Get("part"), "contentDetails") {
				t.Errorf("videos part = %q, mau ada contentDetails", r.URL.Query().Get("part"))
			}
			io.WriteString(w, `{"items":[
				{"id":"v1","snippet":{"title":"A","publishedAt":"2026-12-01T00:00:00Z"},
				 "status":{"privacyStatus":"public","uploadStatus":"processed"},
				 "contentDetails":{"licensedContent":true,
				   "regionRestriction":{"blocked":["DE","FR"]},
				   "contentRating":{"ytRating":"ytAgeRestricted"}},
				 "statistics":{"viewCount":"10","likeCount":"1"}},
				{"id":"v2","snippet":{"title":"B","publishedAt":"2026-12-02T00:00:00Z"},
				 "status":{"privacyStatus":"private","uploadStatus":"rejected","rejectionReason":"copyright"},
				 "statistics":{"viewCount":"0","likeCount":"0"}}]}`)
		case "/analytics/reports":
			dim := r.URL.Query().Get("dimensions")
			if strings.Contains(dim, "insightTrafficSourceType") {
				io.WriteString(w, `{"columnHeaders":[{"name":"video"},
					{"name":"insightTrafficSourceType"},{"name":"views"}],
					"rows":[["v1","BROWSE",62],["v1","SEARCH",21]]}`)
				return
			}
			io.WriteString(w, `{"columnHeaders":[{"name":"subscribersGained"},
				{"name":"subscribersLost"}],"rows":[[200,44]]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client.AnalyticsBaseURL = client.YouTubeBaseURL[:len(client.YouTubeBaseURL)-len("/youtube")] + "/analytics"

	videos, err := client.ListChannelVideos(context.Background(), "token", "UC1")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]googleapi.VideoInfo{}
	for _, v := range videos {
		byID[v.ID] = v
	}
	if len(byID["v1"].RegionBlocked) != 2 || !byID["v1"].AgeRestricted || !byID["v1"].LicensedContent {
		t.Errorf("restriksi v1 = %+v", byID["v1"])
	}
	if byID["v2"].UploadStatus != "rejected" || byID["v2"].RejectionReason != "copyright" {
		t.Errorf("restriksi v2 = %+v", byID["v2"])
	}
	total, hidden, err := client.ChannelSubscriberCount(context.Background(), "token", "UC1")
	if err != nil || total != 54321 || hidden {
		t.Errorf("subscriber = %d %v %v", total, hidden, err)
	}
	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	delta, err := client.SubscriberChange(context.Background(), "token", "UC1", now.AddDate(0, 0, -27), now)
	if err != nil || delta != 156 {
		t.Errorf("delta subscriber = %d %v, mau 156", delta, err)
	}
	traffic, err := client.TrafficPerVideo(context.Background(), "token", "UC1", now.AddDate(0, 0, -27), now)
	if err != nil || len(traffic["v1"]) != 2 || traffic["v1"][0].Source != "BROWSE" {
		t.Errorf("traffic = %+v %v", traffic, err)
	}
}
