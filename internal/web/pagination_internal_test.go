package web

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPaginate(t *testing.T) {
	items := make([]int, 60)
	for i := range items {
		items[i] = i
	}
	page1, page, pages := paginate(items, 1)
	if len(page1) != 25 || page != 1 || pages != 3 {
		t.Errorf("halaman 1 = %d item, %d/%d", len(page1), page, pages)
	}
	page3, page, _ := paginate(items, 3)
	if len(page3) != 10 || page3[0] != 50 {
		t.Errorf("halaman 3 = %v", page3)
	}
	// Di luar jangkauan: kembali ke halaman terakhir.
	over, page, _ := paginate(items, 99)
	if page != 3 || len(over) != 10 {
		t.Errorf("halaman 99 = %d, %d item", page, len(over))
	}
	under, page, pages := paginate(items, 0)
	if page != 1 || len(under) != 25 || pages != 3 {
		t.Errorf("halaman 0 = %d/%d", page, pages)
	}
	empty, page, pages := paginate([]int{}, 5)
	if len(empty) != 0 || page != 1 || pages != 1 {
		t.Errorf("kosong = %d item %d/%d", len(empty), page, pages)
	}
}

// URL navigasi mempertahankan filter, membuang segar.
func TestPageNavFilterTerjaga(t *testing.T) {
	r := httptest.NewRequest("GET", "/laporan?rentang=7&urut=views&cari=hujan&segar=1&halaman=2", nil)
	nav := pageNav(r, "/laporan", "halaman", 2, 4, 90, "#tab=performa")
	for _, want := range []string{"rentang=7", "urut=views", "cari=hujan", "halaman=3", "#tab=performa"} {
		if !strings.Contains(nav.NextURL, want) {
			t.Errorf("NextURL %q tidak mengandung %q", nav.NextURL, want)
		}
	}
	if strings.Contains(nav.NextURL, "segar") {
		t.Errorf("NextURL tidak boleh membawa segar: %q", nav.NextURL)
	}
	if !strings.Contains(nav.PrevURL, "halaman=1") {
		t.Errorf("PrevURL = %q", nav.PrevURL)
	}
	// Nomor urut global: halaman 2 mulai 26, bukan reset 1.
	if nav.Start != 26 {
		t.Errorf("Start halaman 2 = %d, mau 26", nav.Start)
	}
	if first := pageNav(r, "/laporan", "halaman", 1, 4, 90, ""); first.Start != 1 {
		t.Errorf("Start halaman 1 = %d, mau 1", first.Start)
	}
}
