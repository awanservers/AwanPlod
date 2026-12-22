# AwanPlod

Webapp auto-upload video terjadwal ke YouTube: file diambil dari link
berbagi Google Drive, dialirkan per potongan tanpa disimpan utuh di
server, lalu diupload sebagai privat terjadwal (`private` +
`publishAt`) dan tayang otomatis sesuai jadwal.

## Fitur

- Satu tugas per video: link Drive video/thumbnail, judul, deskripsi,
  tag, kategori, playlist, deklarasi, jadwal tayang.
- Streaming Drive → YouTube per potongan, lanjut dari offset terakhir
  bila server restart di tengah upload.
- RBAC: 1 akun terikat 1 channel; admin melihat semua, pengguna hanya
  channel, tugas, dan log miliknya.
- Kredensial OAuth Google diisi admin di panel (upload file JSON
  `client_secret` atau tempel manual), tersimpan terenkripsi.
- Halaman publik `/about`, `/privacy`, `/terms` untuk Branding proyek
  Google Cloud.

Catatan: API resmi YouTube tidak bisa membuat draft, jadi hasilnya
terjadwal, bukan draft. Kuota bawaan proyek Google Cloud 100
upload/hari, berbagi semua channel dalam proyek itu.

## Jalan dengan Docker

```sh
cp .env.example .env
openssl rand -hex 32   # tempel hasilnya sebagai AWANPLOD_SECRET di .env
docker compose up -d --build
curl http://127.0.0.1:8080/healthz
```

Panel bind ke `127.0.0.1:8080`; akses publik lewat reverse proxy TLS
di host yang sama. Kunjungan pertama membuka halaman setup untuk
membuat akun admin pertama, buat segera sebelum panel dibuka publik.

Environment wajib hanya `AWANPLOD_SECRET` (minimal 32 karakter).
Opsional: `AWANPLOD_PUBLIC_ORIGIN` (mis. `https://example.com`, pin
origin untuk Redirect URI OAuth), `TRUST_PROXY`, `PORT` (default
`8080`), `DATA_DIR` (default `./data`, di Docker `/data`).

## Jalan lokal

Butuh Go 1.27.5.

```sh
AWANPLOD_SECRET="$(openssl rand -hex 32)" go run ./cmd/awanplod
```

Buka http://localhost:8080.

## Tes

```sh
go vet ./...
go test ./... -count=1
```

## Dokumentasi

- Desain: [`docs/2026-12-22-awanplod-design.md`](docs/2026-12-22-awanplod-design.md)
- Rencana pembangunan: [`docs/2026-12-22-awanplod-plan.md`](docs/2026-12-22-awanplod-plan.md)
- Known issues: [`docs/known-issues.md`](docs/known-issues.md)
- Panduan proyek Google Cloud ada di panel: Pengaturan → Panduan
  Google Cloud.
