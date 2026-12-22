package googleapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
)

// Playlist adalah satu playlist YouTube milik channel.
type Playlist struct {
	ID      string
	Title   string
	Privacy string // public, unlisted, private
}

// ListPlaylists mengambil playlist milik channel pemberi izin
// (playlists.list?mine=true), mengikuti pagination sampai habis.
func (c *Client) ListPlaylists(ctx context.Context, accessToken string) ([]Playlist, error) {
	var out []Playlist
	pageToken := ""
	for {
		q := url.Values{
			"part":       {"snippet,status"},
			"mine":       {"true"},
			"maxResults": {"50"},
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var payload struct {
			NextPageToken string `json:"nextPageToken"`
			Items         []struct {
				ID      string `json:"id"`
				Snippet struct {
					Title string `json:"title"`
				} `json:"snippet"`
				Status struct {
					PrivacyStatus string `json:"privacyStatus"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := c.getJSON(ctx, c.youtubeBaseURL()+"/playlists?"+q.Encode(), accessToken, &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Items {
			if item.ID == "" {
				continue
			}
			out = append(out, Playlist{ID: item.ID, Title: item.Snippet.Title, Privacy: item.Status.PrivacyStatus})
		}
		if payload.NextPageToken == "" {
			return out, nil
		}
		pageToken = payload.NextPageToken
	}
}

// postJSON mengirim POST JSON terautentikasi dan mendekode responsnya.
func (c *Client) postJSON(ctx context.Context, rawURL, accessToken string, payload any, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return &Error{Message: humanMessage("", 0)}
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return &Error{Status: resp.StatusCode, Message: humanMessage("", resp.StatusCode)}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return parseGoogleError(resp.StatusCode, respBody, resp.Header)
	}
	if out != nil {
		if err := json.Unmarshal(respBody, out); err != nil {
			return &Error{Status: resp.StatusCode,
				Message: "Respons Google tidak bisa dibaca. Coba lagi nanti."}
		}
	}
	return nil
}

// CreatePlaylist membuat playlist baru (playlists.insert) dan
// mengembalikan ID-nya.
func (c *Client) CreatePlaylist(ctx context.Context, accessToken, title, privacy string) (string, error) {
	q := url.Values{"part": {"snippet,status"}}
	payload := map[string]any{
		"snippet": map[string]any{"title": title},
		"status":  map[string]any{"privacyStatus": privacy},
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := c.postJSON(ctx, c.youtubeBaseURL()+"/playlists?"+q.Encode(), accessToken, payload, &created); err != nil {
		return "", err
	}
	if created.ID == "" {
		return "", &Error{Message: "Respons Google tidak bisa dibaca. Coba lagi nanti."}
	}
	return created.ID, nil
}

// PlaylistContainsVideo memeriksa video sudah ada di playlist
// (playlistItems.list dengan filter videoId), untuk idempotensi retry.
func (c *Client) PlaylistContainsVideo(ctx context.Context, accessToken, playlistID, videoID string) (bool, error) {
	q := url.Values{
		"part":       {"snippet"},
		"playlistId": {playlistID},
		"videoId":    {videoID},
		"maxResults": {"1"},
	}
	var payload struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, c.youtubeBaseURL()+"/playlistItems?"+q.Encode(), accessToken, &payload); err != nil {
		return false, err
	}
	return len(payload.Items) > 0, nil
}

// AddVideoToPlaylist memasukkan video ke playlist
// (playlistItems.insert).
func (c *Client) AddVideoToPlaylist(ctx context.Context, accessToken, playlistID, videoID string) error {
	q := url.Values{"part": {"snippet"}}
	payload := map[string]any{
		"snippet": map[string]any{
			"playlistId": playlistID,
			"resourceId": map[string]any{"kind": "youtube#video", "videoId": videoID},
		},
	}
	return c.postJSON(ctx, c.youtubeBaseURL()+"/playlistItems?"+q.Encode(), accessToken, payload, nil)
}
