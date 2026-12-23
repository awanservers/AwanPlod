# AwanPlod — Desain v0.1 (2026-12-22)

## Tujuan
Jembatan Muse produksi → Google Drive (link berbagi) → AwanPlod (VPS prod) → YouTube terjadwal.
Muse produksi sudah berhasil upload file konten (1 GB+) ke Drive, tetapi upload
langsung ke YouTube sering putus dan menautkan channel ke akun Muse itu ribet.

## Keputusan terkunci (user, 2026-12-22)
- Nama: **AwanPlod**. Stack: **Go satu binary + SQLite**, server-rendered, Docker.
- **RBAC 1 akun = 1 channel** (keputusan user 2026-12-22): Admin
  (semua akun/channel, kelola user, kredensial, semua
  tugas+log + filter per akun/channel) dan Pengguna (hanya channel,
  tugas, log akunnya; form tugas terkunci ke channel miliknya).
  `channels.owner_user_id` unik parsial di DB + handler. Penautan
  dua jalur terkonfirmasi user: pengguna menautkan channel-nya
  sendiri, atau admin memilih akun tujuan saat memulai OAuth
  (state mengikat pelaku + target server-side, callback tidak bisa
  memanipulasi); admin juga bisa untuk akunnya sendiri. Akun
  berchannel tidak bisa ditimpa tanpa admin putuskan ikatan lama;
  channel milik akun lain ditolak; akun Google multi-channel
  ditolak kecuali tautkan ulang channel yang sudah terikat. Log
  aktivitas per akun (login, tautkan/putus, tugas, hasil upload)
  tanpa secret. Menu Pengguna admin: buat/nonaktifkan/aktifkan/
  reset sandi/putuskan ikatan; akun nonaktif sesi tercabut, tugas
  antre ditahan perlu_perhatian, streaming ditahan di batas chunk
  (sesi dipertahankan), aktif lagi tugas layak kembali antre.
  Migrasi v7: channel tertua milik admin pertama, sisanya tanpa
  owner (admin saja), tugas lama owner mengikuti channel/pembuat.
- Tiap channel YouTube ditautkan sekali ke AwanPlod via OAuth
  (channel boleh beda-beda akun Google; proyek Google External +
  Publish Production tanpa verifikasi, klik lewat layar unverified,
  batas 100 pengguna).
- **Drive via link berbagi saja** (keputusan user 2026-12-22 sesudah
  v0.1): tidak ada tautkan akun Drive, tidak ada scope Drive. File
  video/thumbnail wajib dibagikan anyone-with-link; AwanPlod mengambil
  file dari link yang diberikan operator, tanpa akses akun Drive.
- Muse produksi membuka browser, login AwanPlod, membuat satu tugas per video:
  channel, link Drive video, link Drive thumbnail (opsional), judul, deskripsi,
  tag, kategori, deklarasi made-for-kids + konten sintetis/AI, jadwal tayang.
  Judul/deskripsi/tag/jadwal tiap video beda dan hanya Muse produksi yang tahu;
  AwanPlod tidak menebak metadata dan tidak memantau folder Drive.
- Draft sejati tidak bisa dibuat API resmi YouTube (hanya public/private/unlisted;
  draft = wizard Studio belum selesai). User memilih **dijadwalkan**:
  upload `privacyStatus=private` + `publishAt` dari tugas → tampil Scheduled di
  YouTube Studio, tayang otomatis sesuai jadwal, user bisa geser/batalkan di Studio.
- AwanPlod jalan sendiri 24 jam di VPS prod user sebagai service/container.

## Transfer file: streaming, tanpa simpan file utuh di VPS
File 1 GB+ **tidak disimpan utuh** di disk VPS. Worker memompa per potongan:
ambil rentang byte dari link berbagi Drive lewat endpoint publik
`drive.usercontent.google.com/download?...&confirm=t` + header
`Range` (resourcekey diteruskan bila ada; API key Drive dihapus
total atas keputusan user 2026-12-22) → kirim potongan yang sama ke
sesi resumable YouTube
(`videos.insert`, chunk kelipatan 256 KB, pakai 8 MiB) → lanjut potongan berikut.
Buffer hanya 1–2 potongan di memori (±8–16 MB). Thumbnail (<2 MB) boleh di memori.
Bandwidth tetap lewat VPS dua arah (Drive→VPS→YouTube); disk nyaris nol.
- Putus di tengah: tanya offset terakhir ke sesi YouTube, ambil ulang rentang
  Drive dari offset itu. Sesi upload URI + offset disimpan di SQLite, jadi
  restart VPS/container melanjutkan, bukan mengulang dari nol.
- Sesi YouTube kedaluwarsa (404): mulai sesi baru, streaming ulang dari Drive.
- Ukuran + MIME diambil dari header respons probe Range kecil
  sebelum mulai; panjang tiap potongan diverifikasi ketat (206
  Content-Range persis, atau 200 hanya offset 0 dengan panjang
  persis); halaman HTML peringatan/kuota/login selalu ditolak
  bersih, tidak pernah ke YouTube.
- Akses link dicek ringan saat tugas dibuat (metadata/Range kecil,
  timeout wajar): link privat ditolak dengan pesan jelas.
- Satu worker (satu tugas jalan) di v0.1 agar bandwidth/disk terkendali;
  antrean FIFO, urutan bisa dilihat di dashboard.

## Pengaman jadwal & duplikat
- Jadwal wajib di masa depan; minimal lead time 60 menit saat tugas dibuat.
- Sebelum sesi upload dimulai, jadwal dicek lagi: kalau sudah lewat/terlalu
  mepet (<30 menit), tugas **ditahan** status `perlu_perhatian`, tidak diupload,
  tidak tayang langsung. Muse/user edit jadwal lalu lanjutkan.
- Unik (channel, drive_file_id) untuk tugas aktif/selesai: submit dobel ditolak.
- `notifySubscribers=false`. Privacy tidak bisa dipilih pengguna: selalu
  private + publishAt.

## Akun & akses
- Login panel: Admin + Pengguna (satu akun per channel/Muse
  produksi, RBAC di atas). Pengguna hanya channel/tugas/log
  miliknya; tidak bisa membuka Pengaturan, menu Pengguna, atau
  kredensial, dan tidak bisa memutuskan ikatan channel sendiri.
- Kredensial OAuth Google (Client ID/Secret) diisi admin lewat
  panel (tempel manual atau upload file JSON client_secret),
  terenkripsi AES-256-GCM, tidak pernah tampil balik; redirect URI
  otomatis dari origin. Satu project Google Cloud untuk semua
  channel.
- Scope hanya YouTube: `youtube.upload` + `youtube.force-ssl`
  (thumbnail) + `youtube.readonly` (identitas + daftar video) +
  `yt-analytics.readonly` (performa per video menu Laporan).
  Channel lama tanpa scope analytics tetap bisa upload; menu Laporan
  meminta tautkan ulang. Project Google perlu YouTube Data API v3 +
  YouTube Analytics API + YouTube Reporting API aktif (Reporting
  untuk impressions/CTR, scope sama).
- Menu Laporan: performa per video (default terbaru, filter
  rentang/urut/cari, pagination 25) + stok terjadwal, cache 30 menit.
  Kolom: views, impressions + CTR (Reporting API
  channel_reach_basic_a1, CSV harian disimpan SQLite migrasi v11,
  CTR agregat tertimbang impressions, job dibuat otomatis, laporan
  pertama maks 48 jam + historical 30 hari), watch time, rata-rata
  + % ditonton, subs, likes, sumber traffic top-2, restriksi Data
  API (klaim Content ID non-blokir tidak terlihat via API, label
  jujur). Header total subscriber + perubahan 28 hari.
  Daftar panjang lain (Beranda, Log, Pengguna, Channel) juga
  pagination 25 per halaman, filter terjaga.
- Refresh token channel terenkripsi AES-256-GCM di SQLite.
  Migrasi v6 menghapus tabel/kolom token Drive lama tuntas; data
  user/channel/tugas lama utuh, resource key link disimpan per tugas.
- Password argon2id, sesi bisa dicabut, CSRF di semua form, rate limit login.
- Halaman publik `/about`, `/privacy`, `/terms` tanpa login, saling menautkan.
  Keputusan user 2026-12-22: halaman ini **milik AwanPlod sendiri** untuk
  Branding proyek Google Cloud AwanPlod saat Publish ke Production — isi
  menyebut AwanPlod dan data Google yang diaksesnya (YouTube upload/thumbnail/
  identitas channel; file Drive dari link berbagi anyone-with-link
  yang diberikan pengguna, tanpa akses akun Drive), bukan digabung
  dengan AwanStream.
  Proyek Google Cloud AwanPlod terpisah dari AwanStream; mirror AwanStream
  urusan terpisah.

## Halaman v0.1
- Login, Beranda (antrean + status + progress %, link Studio hasil),
  Tugas baru (form di atas), Detail tugas (metadata, jadwal, status, error,
  tombol batal/ulangi/edit jadwal sebelum upload), Channel (tautkan
  dua jalur/cek/putus khusus admin, status + pemilik), Log aktivitas
  per akun, Pengguna khusus admin, Pengaturan khusus admin
  (kredensial OAuth, sandi sendiri, panduan Google Cloud), halaman publik
  about/privacy/terms. Tidak ada halaman Drive.
- UI dark slate (#0F172A/#1E293B/#243143/#334155) aksen teal, tanpa neon/glow,
  tanpa garis aksen kiri, daftar lebar bukan kartu sempit. Screenshot QA
  sebelum rilis.

## Status tugas
`antre → mengambil (streaming) → mengupload → memasang_thumbnail → selesai`
dengan cabang `gagal` (retry backoff, error bahasa manusia), `dibatalkan`,
`perlu_perhatian` (jadwal lewat, channel putus, link Drive privat/
kuota unduhan, kuota upload habis).
Kuota bawaan project: 100 upload/hari; error kuota tidak di-retry membabi buta.

## Di luar scope v0.1
Pantau folder Drive otomatis, metadata.json, API token untuk script,
upload file langsung dari browser, transcode/ffmpeg, publish manual dari panel,
multi-worker, notifikasi WhatsApp/email.

## Deploy
Docker satu container, port 8080, volume data (SQLite), env wajib hanya
`AWANPLOD_SECRET` (kunci enkripsi+sesi). Domain pilihan user 2026-12-22:
**awanplod.awanservers.com** (pakai d, ikut nama app) di VPS prod user.
Nilai Branding Google: homepage `https://awanplod.awanservers.com/about`,
privacy `https://awanplod.awanservers.com/privacy`, terms
`https://awanplod.awanservers.com/terms`, Authorized domain
`awanservers.com`. Redirect URI OAuth dari origin domain itu (path persis
ditentukan kode dan ditampilkan panel untuk ditempel ke Google Cloud).
Repo lokal dulu; push/rilis GitHub sesudah QA dan persetujuan user.
