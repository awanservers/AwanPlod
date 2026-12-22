package googleapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPlaylistListCreateAddContains(t *testing.T) {
	var createBody, addBody map[string]any
	client, _ := mockGoogleServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/youtube/playlists":
			if r.URL.Query().Get("mine") != "true" {
				t.Errorf("playlists.list tanpa mine=true: %s", r.URL)
			}
			if r.URL.Query().Get("pageToken") == "" {
				io.WriteString(w, `{"nextPageToken":"hal2","items":[{"id":"PL1","snippet":{"title":"Santai"},"status":{"privacyStatus":"public"}}]}`)
			} else {
				io.WriteString(w, `{"items":[{"id":"PL2","snippet":{"title":"Fokus"},"status":{"privacyStatus":"private"}}]}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/youtube/playlists":
			json.NewDecoder(r.Body).Decode(&createBody)
			io.WriteString(w, `{"id":"PLbaru"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/youtube/playlistItems":
			if r.URL.Query().Get("videoId") == "vidAda" {
				io.WriteString(w, `{"items":[{"id":"item1"}]}`)
			} else {
				io.WriteString(w, `{"items":[]}`)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/youtube/playlistItems":
			json.NewDecoder(r.Body).Decode(&addBody)
			io.WriteString(w, `{"id":"itemBaru"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := context.Background()
	playlists, err := client.ListPlaylists(ctx, "akses")
	if err != nil || len(playlists) != 2 || playlists[0].Title != "Santai" ||
		playlists[1].Privacy != "private" {
		t.Fatalf("ListPlaylists = %+v, %v", playlists, err)
	}
	id, err := client.CreatePlaylist(ctx, "akses", "Baru", "unlisted")
	if err != nil || id != "PLbaru" {
		t.Fatalf("CreatePlaylist = %q, %v", id, err)
	}
	if !strings.Contains(toJSON(createBody), `"privacyStatus":"unlisted"`) {
		t.Errorf("body create = %v", createBody)
	}
	contains, err := client.PlaylistContainsVideo(ctx, "akses", "PL1", "vidAda")
	if err != nil || !contains {
		t.Errorf("contains ada = %v, %v", contains, err)
	}
	contains, err = client.PlaylistContainsVideo(ctx, "akses", "PL1", "vidLain")
	if err != nil || contains {
		t.Errorf("contains tidak ada = %v, %v", contains, err)
	}
	if err := client.AddVideoToPlaylist(ctx, "akses", "PL1", "vidBaru"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toJSON(addBody), `"playlistId":"PL1"`) ||
		!strings.Contains(toJSON(addBody), `"videoId":"vidBaru"`) {
		t.Errorf("body add = %v", addBody)
	}
}

func toJSON(v any) string {
	body, _ := json.Marshal(v)
	return string(body)
}
