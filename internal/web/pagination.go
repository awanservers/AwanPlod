package web

import (
	"net/http"
	"net/url"
	"strconv"
)

// pageSize adalah jumlah baris per halaman semua daftar panel.
const pageSize = 25

// pageView adalah navigasi halaman satu daftar. URL Sebelumnya/
// Berikutnya mempertahankan semua parameter filter yang sedang aktif.
type pageView struct {
	Page    int
	Pages   int
	Total   int
	// Start adalah nomor urut global baris pertama halaman ini
	// (halaman 2 mulai 26), untuk kolom No. daftar.
	Start   int
	PrevURL string
	NextURL string
}

// requestedPage membaca parameter halaman; nilai rusak/kurang dari 1
// dianggap halaman pertama.
func requestedPage(r *http.Request, param string) int {
	n, err := strconv.Atoi(r.URL.Query().Get(param))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// paginate memotong items untuk halaman diminta. Halaman di luar
// jangkauan ditarik ke halaman terakhir yang ada.
func paginate[T any](items []T, page int) ([]T, int, int) {
	total := len(items)
	pages := (total + pageSize - 1) / pageSize
	if pages < 1 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	if page < 1 {
		page = 1
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	if start > total {
		start = total
	}
	return items[start:end], page, pages
}

// pageNav membangun navigasi halaman untuk path dengan query request
// saat ini (filter terjaga), mengganti parameter halaman saja.
// fragment opsional (mis. "#tab=stok") ditempel di akhir URL.
func pageNav(r *http.Request, path, param string, page, pages, total int, fragment string) pageView {
	view := pageView{Page: page, Pages: pages, Total: total, Start: (page-1)*pageSize + 1}
	build := func(target int) string {
		q := url.Values{}
		for key, values := range r.URL.Query() {
			if key == "segar" {
				continue // Muat Ulang tidak ikut pindah halaman
			}
			q[key] = append([]string{}, values...)
		}
		q.Set(param, strconv.Itoa(target))
		return path + "?" + q.Encode() + fragment
	}
	if page > 1 {
		view.PrevURL = build(page - 1)
	}
	if page < pages {
		view.NextURL = build(page + 1)
	}
	return view
}
