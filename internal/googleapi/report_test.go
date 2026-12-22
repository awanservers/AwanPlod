package googleapi_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
)

func TestListChannelVideosDanAnalytics(t *testing.T) {
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/youtube/channels":
			io.WriteString(w, `{"items":[{"id":"UC1","contentDetails":{"relatedPlaylists":{"uploads":"UU1"}}}]}`)
		case "/youtube/playlistItems":
			io.WriteString(w, `{"items":[{"contentDetails":{"videoId":"v2"}},{"contentDetails":{"videoId":"v1"}}]}`)
		case "/youtube/videos":
			io.WriteString(w, `{"items":[
				{"id":"v1","snippet":{"title":"Lama","publishedAt":"2026-12-01T00:00:00Z"},
				 "status":{"privacyStatus":"public"},"statistics":{"viewCount":"100","likeCount":"9"}},
				{"id":"v2","snippet":{"title":"Baru","publishedAt":"2026-12-20T00:00:00Z"},
				 "status":{"privacyStatus":"private","publishAt":"2026-12-25T02:45:00Z"},
				 "statistics":{"viewCount":"0","likeCount":"0"}}]}`)
		case "/analytics/reports":
			if r.URL.Query().Get("ids") != "channel==UC1" {
				t.Errorf("ids = %q", r.URL.Query().Get("ids"))
			}
			io.WriteString(w, `{"columnHeaders":[
				{"name":"video"},{"name":"views"},{"name":"estimatedMinutesWatched"},
				{"name":"averageViewDuration"},{"name":"averageViewPercentage"},
				{"name":"subscribersGained"},{"name":"likes"}],
				"rows":[["v1",80,1200,600,55.5,7,8]]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	client.AnalyticsBaseURL = client.YouTubeBaseURL[:len(client.YouTubeBaseURL)-len("/youtube")] + "/analytics"

	videos, err := client.ListChannelVideos(context.Background(), "token", "UC1")
	if err != nil {
		t.Fatal(err)
	}
	if len(videos) != 2 || videos[0].ID != "v2" || videos[1].ID != "v1" {
		t.Fatalf("urutan playlist tidak dipertahankan: %+v", videos)
	}
	if videos[0].PublishAt.IsZero() || videos[1].ViewCount != 100 {
		t.Errorf("video = %+v", videos)
	}
	metrics, err := client.AnalyticsPerVideo(context.Background(), "token", "UC1",
		time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	m := metrics["v1"]
	if m.Views != 80 || m.EstimatedMinutesWatch != 1200 || m.AverageViewPercentage != 55.5 || m.SubscribersGained != 7 {
		t.Errorf("metrics = %+v", m)
	}
}

func TestAnalyticsUnavailable(t *testing.T) {
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":{"code":403,"errors":[{"reason":"insufficientPermissions"}]}}`)
	})
	client.AnalyticsBaseURL = client.YouTubeBaseURL[:len(client.YouTubeBaseURL)-len("/youtube")] + "/analytics"
	_, err := client.AnalyticsPerVideo(context.Background(), "token", "UC1", time.Now(), time.Now())
	if !googleapi.IsAnalyticsUnavailable(err) {
		t.Errorf("err = %v, mau analytics unavailable", err)
	}
}
