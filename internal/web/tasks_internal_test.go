package web

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseDriveLinkSegalaBentuk(t *testing.T) {
	const id = "1AbC_dEf-GhIjKlMnOpQrStUvWxYz0123"
	valid := []string{
		id,
		"  " + id + "  ",
		"https://drive.google.com/file/d/" + id + "/view?usp=sharing",
		"https://drive.google.com/file/d/" + id + "/view",
		"https://drive.google.com/file/d/" + id,
		"https://drive.google.com/drive/u/0/file/d/" + id + "/view",
		"https://drive.google.com/open?id=" + id,
		"https://drive.google.com/uc?id=" + id + "&export=download",
		"https://drive.google.com/uc?export=download&id=" + id,
		"https://drive.google.com/thumbnail?id=" + id + "&sz=w320",
	}
	for _, raw := range valid {
		if got, rk := parseDriveLink(raw); got != id || rk != "" {
			t.Errorf("parseDriveLink(%q) = %q/%q, mau %q tanpa resourcekey", raw, got, rk, id)
		}
	}
	// Resource key ikut terambil dari semua bentuk link.
	for _, raw := range []string{
		"https://drive.google.com/file/d/" + id + "/view?usp=sharing&resourcekey=rk-1_ABC",
		"https://drive.google.com/open?id=" + id + "&resourcekey=rk-1_ABC",
		"https://drive.google.com/uc?id=" + id + "&export=download&resourcekey=rk-1_ABC",
	} {
		if got, rk := parseDriveLink(raw); got != id || rk != "rk-1_ABC" {
			t.Errorf("parseDriveLink(%q) = %q/%q, mau %q/rk-1_ABC", raw, got, rk, id)
		}
	}

	invalid := []string{
		"",
		"pendek",
		"bukan-link-drive", // kata biasa, bukan ID (QA Task 5)
		"https://drive.google.com/drive/folders/" + id,
		"https://drive.google.com/file/d/pendek/view",
		"https://drive.google.com/open?id=pendek",
		"https://drive.google.com/open",
		"https://example.com/file/d/" + id + "/view",
		"https://drive.google.com.evil.example/file/d/" + id + "/view",
		"https://evil-drive.google.com/file/d/" + id + "/view",
		"https://drive.google.com@evil.example/file/d/" + id + "/view",
		"ftp://drive.google.com/file/d/" + id + "/view",
		"javascript:alert(1)",
		id + "/view",
		"https://docs.google.com/document/d/" + id + "/edit",
		"https://drive.google.com/file/d/" + id + "/view?resourcekey=tidak sah!",
	}
	for _, raw := range invalid {
		if got, _ := parseDriveLink(raw); got != "" {
			t.Errorf("parseDriveLink(%q) = %q, mau ditolak", raw, got)
		}
	}
}

func TestParseScheduleZonaWaktuKeUTC(t *testing.T) {
	cases := []struct {
		zone string
		want time.Time
	}{
		{"WIB", time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)},
		{"WITA", time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)},
		{"WIT", time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		got, msg := parseSchedule("2026-12-23", "09:00", tc.zone)
		if msg != "" || !got.Equal(tc.want) {
			t.Errorf("parseSchedule %s = %v (%q), mau %v", tc.zone, got, msg, tc.want)
		}
	}
	for _, bad := range [][3]string{
		{"", "09:00", "WIB"},
		{"2026-12-23", "", "WIB"},
		{"2026-02-30", "09:00", "WIB"},
		{"23-12-2026", "09:00", "WIB"},
		{"2026-12-23", "25:00", "WIB"},
		{"2026-12-23", "09:00", "Zona/Ngawur"},
		{"2026-12-23", "09:00", ""},
	} {
		if _, msg := parseSchedule(bad[0], bad[1], bad[2]); msg == "" {
			t.Errorf("parseSchedule%v harus error", bad)
		}
	}
}

func TestScheduleLeadTime(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if msg := scheduleWindowError(now.Add(59*time.Minute), now); msg == "" {
		t.Error("59 menit harus ditolak")
	}
	if msg := scheduleWindowError(now.Add(60*time.Minute), now); msg != "" {
		t.Errorf("tepat 60 menit harus boleh: %s", msg)
	}
	if msg := scheduleWindowError(now.Add(-time.Hour), now); msg == "" {
		t.Error("jadwal lewat harus ditolak")
	}
	// Batas atas wajar 2 tahun.
	if msg := scheduleWindowError(now.AddDate(2, 0, 0), now); msg != "" {
		t.Errorf("tepat 2 tahun harus boleh: %s", msg)
	}
	if msg := scheduleWindowError(now.AddDate(2, 0, 1), now); msg == "" {
		t.Error("lebih dari 2 tahun harus ditolak")
	}
}

func TestParseTags(t *testing.T) {
	tags, msg := parseTags(" musik santai, instrumental ,Musik Santai,, hujan ")
	if msg != "" || len(tags) != 3 || tags[0] != "musik santai" || tags[2] != "hujan" {
		t.Errorf("parseTags = %v (%q)", tags, msg)
	}
	if tags, msg := parseTags(""); msg != "" || len(tags) != 0 {
		t.Errorf("tag kosong = %v (%q)", tags, msg)
	}
	if _, msg := parseTags("tag <b>jahat</b>"); msg == "" {
		t.Error("tag dengan < > harus ditolak")
	}
	if _, msg := parseTags(strings.Repeat("a", 101)); msg == "" {
		t.Error("tag >100 karakter harus ditolak")
	}
	many := make([]string, 31)
	for i := range many {
		many[i] = "tag" + strings.Repeat("x", i+1)
	}
	if _, msg := parseTags(strings.Join(many, ",")); msg == "" {
		t.Error("tag >30 buah harus ditolak")
	}
	// Total gabungan melebihi batas YouTube.
	long := make([]string, 10)
	for i := range long {
		long[i] = strings.Repeat(string(rune('a'+i)), 51)
	}
	if _, msg := parseTags(strings.Join(long, ",")); msg == "" {
		t.Error("total tag terlalu panjang harus ditolak")
	}
}

// Total tag dihitung gaya YouTube: pemisah antar tag 1, tag
// ber-spasi +2 (tanda kutip), cap 500.
func TestParseTagsHitungGayaYouTube(t *testing.T) {
	// 30 tag ber-spasi, total mentah 450, terhitung
	// 450 + 30*2 kutip + 29 pemisah = 539 > 500: ditolak.
	probe := make([]string, 30)
	for i := range probe {
		probe[i] = fmt.Sprintf("tag%02d %s", i, strings.Repeat("x", 9)) // 15 rune
	}
	raw := 0
	for _, tag := range probe {
		raw += len([]rune(tag))
	}
	if raw != 450 {
		t.Fatalf("total mentah probe = %d, mau 450", raw)
	}
	if _, msg := parseTags(strings.Join(probe, ",")); msg == "" {
		t.Error("30 tag ber-spasi total mentah 450 (terhitung 539) harus ditolak")
	}
	// Tepat 500 terhitung diterima, pemisah ikut dihitung:
	// 10 tag ber-spasi total mentah 471 + 20 kutip + 9 pemisah = 500.
	exact := make([]string, 10)
	for i := range exact {
		n := 47
		if i == 0 {
			n = 48
		}
		exact[i] = fmt.Sprintf("tag%02d %s", i, strings.Repeat("y", n-6))
	}
	if tags, msg := parseTags(strings.Join(exact, ",")); msg != "" || len(tags) != 10 {
		t.Errorf("total terhitung tepat 500 harus diterima: %v (%q)", tags, msg)
	}
	// Satu karakter di atasnya ditolak.
	exact[0] += "y"
	if _, msg := parseTags(strings.Join(exact, ",")); msg == "" {
		t.Error("total terhitung 501 harus ditolak")
	}
	// Tanpa spasi: 5 tag total mentah 496 + 4 pemisah = tepat 500.
	plain := make([]string, 5)
	for i := range plain {
		n := 99
		if i == 0 {
			n = 100
		}
		plain[i] = strings.Repeat(string(rune('a'+i)), n)
	}
	if _, msg := parseTags(strings.Join(plain, ",")); msg != "" {
		t.Errorf("total terhitung tepat 500 tanpa spasi harus diterima: %s", msg)
	}
	plain[1] += "b"
	if _, msg := parseTags(strings.Join(plain, ",")); msg == "" {
		t.Error("total terhitung 501 tanpa spasi harus ditolak")
	}
	// Baris baru / karakter kontrol di tag ditolak.
	for _, bad := range []string{"tag\nbaru", "tag\tbaru", "tag\x01baru"} {
		if _, msg := parseTags(bad); msg == "" {
			t.Errorf("parseTags(%q) harus ditolak", bad)
		}
	}
}

func TestZonaBrowserIANADanLabelIndonesia(t *testing.T) {
	// Asia/Makassar = WITA (UTC+8): 20:00 lokal = 12:00 UTC.
	at, msg := parseSchedule("2026-12-23", "20:00", "Asia/Makassar")
	if msg != "" || at.Hour() != 12 {
		t.Errorf("Asia/Makassar = %v %q, mau 12 UTC", at, msg)
	}
	if got := formatPublish(at, "Asia/Makassar"); !strings.HasSuffix(got, " WITA") {
		t.Errorf("label Asia/Makassar = %q, mau akhiran WITA", got)
	}
	// Zona lain tetap bisa, label nama zonanya, bukan label Indonesia.
	at, msg = parseSchedule("2026-12-23", "20:00", "Asia/Singapore")
	if msg != "" || at.Hour() != 12 {
		t.Errorf("Asia/Singapore = %v %q, mau 12 UTC", at, msg)
	}
	if got := formatPublish(at, "Asia/Singapore"); !strings.HasSuffix(got, " Asia/Singapore") {
		t.Errorf("label Asia/Singapore = %q", got)
	}
	if _, msg := parseSchedule("2026-12-23", "20:00", "Zona/Ngawur"); msg == "" {
		t.Error("zona ngawur harus ditolak")
	}
	// Label lama tetap jalan.
	at, msg = parseSchedule("2026-12-23", "20:00", "WIB")
	if msg != "" || at.Hour() != 13 {
		t.Errorf("WIB = %v %q, mau 13 UTC", at, msg)
	}
}
