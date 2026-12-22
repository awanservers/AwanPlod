package web

import (
	"strings"
	"testing"
	"time"

	"github.com/awanservers/AwanPlod/internal/store"
)

// Baris log ringkas: user + aktivitas + objek singkat, jam WIB,
// detail lengkap tetap tersedia.
func TestViewActivityRingkas(t *testing.T) {
	entry := store.ActivityEntry{
		Username: "50rain", ActorLabel: "50rain", Action: "tugas_dibuat",
		Message:   `Tugas "Hujan Besok" dibuat untuk channel "50 States of Rain", tayang 23 Des 2026 02:45 WIB.`,
		TaskID:    7,
		CreatedAt: time.Date(2026, 12, 22, 17, 15, 0, 0, time.UTC),
	}
	v := viewActivity(entry)
	if v.User != "50rain" || v.Activity != "buat tugas" || v.Object != "Hujan Besok" {
		t.Errorf("baris ringkas = %q %q %q", v.User, v.Activity, v.Object)
	}
	if v.WhenShort != "23 Des 00:15 WIB" {
		t.Errorf("WhenShort = %q, mau 23 Des 00:15 WIB", v.WhenShort)
	}
	if !strings.HasSuffix(v.WhenFull, "WIB") || strings.Contains(v.WhenFull, "GMT") {
		t.Errorf("WhenFull harus label WIB: %q", v.WhenFull)
	}
	if v.Message != entry.Message || v.TaskID != 7 {
		t.Errorf("detail hilang: %+v", v)
	}

	// Tanpa aktor: user dari pemilik history; tanpa kutip objek = akun.
	v = viewActivity(store.ActivityEntry{
		Username: "operator", Action: "login", Message: "Berhasil masuk ke panel.",
		CreatedAt: entry.CreatedAt,
	})
	if v.User != "operator" || v.Activity != "masuk panel" || v.Object != "" {
		t.Errorf("login ringkas = %+v", v)
	}
	// Tanpa user sama sekali: Sistem.
	v = viewActivity(store.ActivityEntry{Action: "tugas_selesai", Message: `Upload "X" selesai.`, CreatedAt: entry.CreatedAt})
	if v.User != "Sistem" || v.Activity != "upload selesai" || v.Object != "X" {
		t.Errorf("sistem ringkas = %+v", v)
	}
}
