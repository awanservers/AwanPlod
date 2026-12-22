package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

func TestKredensialGoogle(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.GoogleCredentials(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("kredensial kosong harus ErrNotFound, dapat %v", err)
	}
	if err := st.SaveGoogleCredentials(ctx, "client-1", "v1.ciphertext-1"); err != nil {
		t.Fatal(err)
	}
	creds, err := st.GoogleCredentials(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if creds.ClientID != "client-1" || creds.ClientSecretEnc != "v1.ciphertext-1" {
		t.Errorf("kredensial = %+v", creds)
	}
	// Simpan ulang memperbarui baris yang sama, bukan menambah.
	if err := st.SaveGoogleCredentials(ctx, "client-2", "v1.ciphertext-2"); err != nil {
		t.Fatal(err)
	}
	creds, _ = st.GoogleCredentials(ctx)
	if creds.ClientID != "client-2" {
		t.Errorf("client ID sesudah update = %q", creds.ClientID)
	}
}

func TestChannelUpsertDanStatus(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}

	ch, err := st.UpsertChannel(ctx, "UC123", "Channel Satu", "v1.token-1", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Status != store.StatusConnected || ch.LastCheckedAt.IsZero() {
		t.Errorf("channel baru = %+v, mau terhubung + sudah dicek", ch)
	}

	// Tautkan ulang channel sama: baris sama, token/judul baru.
	again, err := st.UpsertChannel(ctx, "UC123", "Channel Satu Baru", "v1.token-2", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != ch.ID || again.Title != "Channel Satu Baru" || again.RefreshTokenEnc != "v1.token-2" {
		t.Errorf("upsert channel = %+v", again)
	}
	channels, err := st.ListChannels(ctx)
	if err != nil || len(channels) != 1 {
		t.Fatalf("daftar channel = %v, %v; mau 1 baris", channels, err)
	}

	if err := st.UpdateChannelStatus(ctx, ch.ID, store.StatusNeedsRelink, "izin mati"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.ChannelByID(ctx, ch.ID)
	if got.Status != store.StatusNeedsRelink || got.LastError != "izin mati" {
		t.Errorf("status channel = %+v", got)
	}

	if err := st.DeleteChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ChannelByID(ctx, ch.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("channel sesudah putus harus hilang, dapat %v", err)
	}
	if err := st.DeleteChannel(ctx, ch.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("putus dua kali harus ErrNotFound, dapat %v", err)
	}
}

func TestAPIKeyDriveTersimpanTerenkripsi(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.DriveAPIKeyEnc(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("API key kosong harus ErrNotFound, dapat %v", err)
	}
	if err := st.SaveDriveAPIKeyEnc(ctx, "v1.ciphertext-api-key"); err != nil {
		t.Fatal(err)
	}
	enc, err := st.DriveAPIKeyEnc(ctx)
	if err != nil || enc != "v1.ciphertext-api-key" {
		t.Fatalf("API key tersimpan = %q, %v", enc, err)
	}
	if err := st.DeleteDriveAPIKey(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DriveAPIKeyEnc(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("API key sesudah hapus harus ErrNotFound, dapat %v", err)
	}
}

func TestOAuthStateSekaliPakai(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	user, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}

	operator, err := st.CreateUser(ctx, "operator", "hash", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	state := store.OAuthState{
		SessionID:    "hash-sesi",
		UserID:       user.ID,
		TargetUserID: operator.ID,
		Purpose:      store.PurposeChannel,
		RedirectURI:  "https://awanplod.awanservers.com/oauth/callback",
		ExpiresAt:    time.Now().Add(10 * time.Minute),
	}
	if err := st.CreateOAuthState(ctx, "hash-state", state); err != nil {
		t.Fatal(err)
	}
	got, err := st.ConsumeOAuthState(ctx, "hash-state")
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != store.PurposeChannel || got.SessionID != "hash-sesi" ||
		got.UserID != user.ID || got.TargetUserID != operator.ID {
		t.Errorf("state = %+v", got)
	}
	// Pakai kedua kali: sudah habis.
	if _, err := st.ConsumeOAuthState(ctx, "hash-state"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("state dipakai ulang harus ErrNotFound, dapat %v", err)
	}
	if _, err := st.ConsumeOAuthState(ctx, "tidak-ada"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("state palsu harus ErrNotFound, dapat %v", err)
	}
}

func TestMarkAllGoogleNeedsRelink(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.UpsertChannel(ctx, "UC123", "Channel", "v1.token", admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkAllGoogleNeedsRelink(ctx, "client diganti"); err != nil {
		t.Fatal(err)
	}
	channels, _ := st.ListChannels(ctx)
	if channels[0].Status != store.StatusNeedsRelink {
		t.Errorf("status sesudah mark: channel=%q", channels[0].Status)
	}
}
