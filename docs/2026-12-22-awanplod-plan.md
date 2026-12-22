# AwanPlod Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: pola AwanDesa — implementer →
> reviewer segar → fixer → re-reviewer per task, loop dibatasi scope fitur
> (temuan eksotis di luar scope = known issue, bukan pemblokir, kecuali rusak
> data/bocor secret/fitur gagal). Laporkan tiap task selesai ke koordinator.

**Goal:** Webapp Go AwanPlod v0.1 sesuai `docs/2026-12-22-awanplod-design.md`.

**Architecture:** Go satu binary, SQLite (modernc.org/sqlite, pure Go),
server-rendered html/template embed + JS seperlunya, worker antrean in-process
streaming Drive→YouTube per potongan 8 MiB tanpa menyimpan file utuh.

**Tech Stack:** Go 1.27.5 (`~/workspace/tools/go/bin/go`), golang.org/x/crypto
(argon2id), stdlib net/http. Tanpa framework web, tanpa ffmpeg.

**Spec:** `docs/2026-12-22-awanplod-design.md`

## Global Constraints
- Privacy selalu private + publishAt; operator tidak bisa memilih public.
- File video tidak pernah disimpan utuh di disk; buffer maks 2 chunk.
- Token/secret terenkripsi AES-256-GCM, tidak masuk log, tidak tampil balik.
- UI dark slate, tanpa neon/glow, tanpa garis aksen kiri, bahasa Indonesia.
- Tes wajib jalan beneran (bukan skip): `go test ./...` hijau tiap task.

## Review Focus
- Jadwal lewat/mepet saat upload mulai → ditahan, tidak tayang langsung.
- Restart di tengah streaming → lanjut dari offset sesi YouTube.
- Submit dobel file+channel sama → ditolak.
- Channel/Drive terputus / refresh token mati → status jelas, bukan crash.
- Chunk Drive pendek/berubah ukuran di tengah → gagal bersih, bisa ulangi.

### Task 1: Fondasi, DB, auth, layout, halaman publik
Go module, config env, SQLite + migrasi, user admin/operator (argon2id, sesi
bisa dicabut, CSRF, rate limit login), layout slate, /about /privacy /terms,
health endpoint. Tes: auth, CSRF, migrasi idempoten.

### Task 2: Kredensial OAuth + tautkan channel YouTube & Drive
Form Client ID/Secret terenkripsi, redirect URI otomatis, OAuth flow state,
simpan refresh token terenkripsi, daftar channel (identitas via readonly),
tautkan/putus Drive readonly, status koneksi divalidasi. Tes: enkripsi,
state mismatch ditolak, token tidak tampil di HTML/log. Google API di-mock
httptest.

### Task 3: Tugas: form, validasi, antrean, dashboard
Form tugas lengkap (channel, link Drive video/thumbnail → parse file ID,
judul ≤100, deskripsi, tag, kategori, made-for-kids, sintetis, jadwal +
zona WIB/WITA/WIT, lead time ≥60 mnt), unik channel+file, daftar/detail
tugas, batal/edit jadwal sebelum upload, progress via polling JSON.
Tes: parse link Drive segala bentuk, validasi jadwal, duplikat ditolak,
operator tidak bisa akses pengaturan.

### Task 4: Worker streaming Drive → YouTube terjadwal
Metadata Drive (size/mime/md5), sesi resumable videos.insert private+publishAt
notifySubscribers=false, pompa chunk 8 MiB Range Drive → PUT YouTube,
persist sesi+offset, resume sesudah restart, retry backoff 5xx/jaringan,
kuota tidak di-retry, guard jadwal <30 mnt ditahan, thumbnail thumbnails.set,
status + error bahasa manusia, link Studio. Tes: mock Drive+YouTube httptest
termasuk putus di tengah, restart resume, sesi 404 mulai baru, jadwal lewat.

### Task 5: QA menyeluruh + screenshot
Audit tiap menu/kontrol (fungsi + visual lebar/sempit), perbaiki temuan
dalam scope, screenshot beranda/form/channel untuk user.

### Task 6: Docker + README deploy
Dockerfile multi-stage non-root, compose contoh, README (env, domain/TLS
reverse proxy, langkah Google Cloud OAuth + Branding + Publish Production,
tautkan channel/Drive, buat operator untuk Muse produksi). Tes: build image,
container healthy, login 200, data persisten sesudah restart container.
Push GitHub/rilis hanya sesudah persetujuan user.
