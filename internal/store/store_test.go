package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestMigrasiIdempoten(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.CreateFirstAdmin(ctx, "admin", "hash-pertama")
	if err != nil {
		t.Fatal(err)
	}

	// Migrasi dijalankan lagi berkali-kali: tidak error, data utuh.
	for i := 0; i < 2; i++ {
		if err := st.Migrate(ctx); err != nil {
			t.Fatalf("migrasi ulang ke-%d: %v", i+1, err)
		}
	}
	got, err := st.UserByID(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "admin" || got.Role != store.RoleAdmin {
		t.Errorf("pengguna berubah sesudah migrasi ulang: %+v", got)
	}
}

func TestCreateFirstAdminHanyaSekali(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.CreateFirstAdmin(ctx, "admin", "hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateFirstAdmin(ctx, "penyusup", "hash"); !errors.Is(err, store.ErrAlreadySetup) {
		t.Fatalf("setup kedua harus ErrAlreadySetup, dapat %v", err)
	}
	n, err := st.CountUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("jumlah pengguna = %d, mau 1", n)
	}
}

func TestUsernameUnikTidakPekaHuruf(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.CreateUser(ctx, "Operator", "hash", store.RoleOperator); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "operator", "hash", store.RoleOperator); err == nil {
		t.Error("username sama beda huruf besar/kecil harus ditolak")
	}
	got, err := st.UserByUsername(ctx, "OPERATOR")
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != store.RoleOperator {
		t.Errorf("role = %q, mau operator", got.Role)
	}
	if _, err := st.UserByUsername(ctx, "tidak-ada"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("pengguna tidak ada harus ErrNotFound, dapat %v", err)
	}
}

func TestSesiDanPencabutan(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := st.CreateSession(ctx, "sesi-1", user, expires); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "sesi-2", user, expires); err != nil {
		t.Fatal(err)
	}
	got, err := st.UserBySession(ctx, "sesi-1")
	if err != nil || got.ID != user.ID {
		t.Fatalf("sesi sah harus mengembalikan pengguna: %v %+v", err, got)
	}

	// Logout: satu sesi dicabut, sesi lain tetap jalan.
	if err := st.DeleteSession(ctx, "sesi-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "sesi-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("sesi sesudah logout harus tidak berlaku, dapat %v", err)
	}
	if _, err := st.UserBySession(ctx, "sesi-2"); err != nil {
		t.Errorf("sesi lain harus tetap berlaku: %v", err)
	}

	// Cabut semua: session_version naik, sesi lama mati.
	if err := st.RevokeAllSessions(ctx, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "sesi-2"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("sesi sesudah cabut-semua harus tidak berlaku, dapat %v", err)
	}
	// Sesi baru dengan versi lama (mis. dibuat sebelum pencabutan) juga mati.
	if err := st.CreateSession(ctx, "sesi-usang", user, expires); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "sesi-usang"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("sesi versi lama harus tidak berlaku, dapat %v", err)
	}
}

func TestSesiKedaluwarsa(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	user, err := st.CreateFirstAdmin(ctx, "admin", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "sesi-lama", user, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "sesi-lama"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("sesi kedaluwarsa harus tidak berlaku, dapat %v", err)
	}
}

func TestSettings(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	if _, err := st.GetSetting(ctx, "belum-ada"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("pengaturan kosong harus ErrNotFound, dapat %v", err)
	}
	if err := st.SetSetting(ctx, "kunci", "nilai-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "kunci", "nilai-2"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSetting(ctx, "kunci")
	if err != nil {
		t.Fatal(err)
	}
	if got != "nilai-2" {
		t.Errorf("nilai = %q, mau nilai-2", got)
	}
}

// TestKelolaOperatorStore: daftar pengguna, nama dobel, hapus operator
// (admin tidak bisa), dan ganti kata sandi mencabut sesi (QA Task 5).
func TestKelolaOperatorStore(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	admin, err := st.CreateFirstAdmin(ctx, "admin", "hash-admin")
	if err != nil {
		t.Fatal(err)
	}
	op, err := st.CreateUser(ctx, "operator1", "hash-op", store.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "OPERATOR1", "hash", store.RoleOperator); !errors.Is(err, store.ErrUsernameTaken) {
		t.Errorf("nama dobel beda huruf = %v, mau ErrUsernameTaken", err)
	}
	users, err := st.ListUsers(ctx)
	if err != nil || len(users) != 2 || users[0].Username != "admin" || users[1].Username != "operator1" {
		t.Errorf("ListUsers = %+v, %v", users, err)
	}

	// Sesi operator hidup, lalu kata sandi diganti: sesi ikut mati.
	if err := st.CreateSession(ctx, "sesi-op", op, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdatePassword(ctx, op.ID, "hash-op-baru"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserBySession(ctx, "sesi-op"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("sesi sesudah ganti sandi = %v, mau ErrNotFound", err)
	}
	got, err := st.UserByID(ctx, op.ID)
	if err != nil || got.PasswordHash != "hash-op-baru" {
		t.Errorf("hash sesudah ganti = %+v, %v", got, err)
	}
	if err := st.UpdatePassword(ctx, 9999, "hash"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ganti sandi ID ngawur = %v, mau ErrNotFound", err)
	}

	// Admin tidak bisa dihapus lewat jalur operator.
	if err := st.DeleteOperator(ctx, admin.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("DeleteOperator(admin) = %v, mau ErrNotFound", err)
	}
	if err := st.DeleteOperator(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UserByID(ctx, op.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("operator sesudah hapus = %v, mau ErrNotFound", err)
	}
}
