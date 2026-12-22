package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/awanservers/AwanPlod/internal/googleapi"
	"github.com/awanservers/AwanPlod/internal/secretbox"
	"github.com/awanservers/AwanPlod/internal/store"
)

// channelPlaylists mengambil daftar playlist channel terhubung lewat
// token channel itu sendiri (playlists.list?mine=true).
func (s *Server) channelPlaylists(ctx context.Context, ch store.Channel) ([]googleapi.Playlist, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	token, err := s.accessTokenFor(ctx, secretbox.ContextChannelRefreshToken,
		ch.RefreshTokenEnc, googleapi.ChannelScopes)
	if err != nil {
		return nil, err
	}
	return s.google.ListPlaylists(ctx, token)
}

// handleChannelPlaylists melayani daftar playlist untuk form Tugas
// Baru. Admin boleh channel mana pun; pengguna hanya channel miliknya
// (channel lain dijawab 404, sama seperti isolasi history).
func (s *Server) handleChannelPlaylists(w http.ResponseWriter, r *http.Request, user *store.User) {
	id, ok := pathID(r)
	if !ok {
		s.notFound(w, r, user)
		return
	}
	ch, err := s.store.ChannelByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) ||
		(user.Role != store.RoleAdmin && ch.OwnerUserID != user.ID) {
		s.notFound(w, r, user)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if ch.Status != store.StatusConnected {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]any{
			"error": "Channel ini sedang tidak terhubung, daftar playlist tidak bisa diambil.",
		})
		return
	}
	playlists, err := s.channelPlaylists(r.Context(), ch)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]any{
			"error": "Daftar playlist tidak bisa diambil dari YouTube. Tugas tetap bisa dibuat tanpa playlist atau dengan playlist baru.",
		})
		return
	}
	type playlistJSON struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Privacy string `json:"privacy"`
	}
	out := make([]playlistJSON, 0, len(playlists))
	for _, pl := range playlists {
		out = append(out, playlistJSON{ID: pl.ID, Title: pl.Title, Privacy: pl.Privacy})
	}
	json.NewEncoder(w).Encode(map[string]any{"playlists": out})
}
