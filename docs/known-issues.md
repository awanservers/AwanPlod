# Known Issues

Catatan temuan review yang sengaja tidak memblokir task berjalan (loop
reviewer dibatasi scope fitur). Tangani saat menyentuh area terkait.

## RBAC 1 akun = 1 channel (2026-12-22)

- **Channel lama tanpa owner** (migrasi v7, channel kedua dst. dari
  masa sebelum RBAC, atau channel akun yang dihapus) hanya terlihat
  admin dan tugasnya masuk history pembuat/admin. Admin memasangkan
  channel seperti itu ke akun tujuan dengan menautkan ulang dari
  halaman Channel (pilih akun tujuan; OAuth akun Google pemilik
  channel yang sama) — tidak ada tombol pasangkan tanpa OAuth,
  sengaja, agar kepemilikan selalu dibuktikan izin Google segar.
- **Akun Google multi-channel (brand)** ditolak saat penautan
  kecuali salah satunya channel yang sudah terikat akun tujuan
  (tautkan ulang). Masuk sebagai akun brand channel tujuan saja.
- **Tugas streaming saat akun dinonaktifkan** menyelesaikan chunk
  yang sedang berjalan lalu ditahan perlu_perhatian di batas chunk
  (termasuk sebelum thumbnail/sinkron jadwal); sesi upload YouTube
  dipertahankan dan dilanjutkan dari offset sesudah akun aktif lagi
  + tugas diulangi/kembali antre. Bila penonaktifan terjadi sesudah
  chunk final, video sudah ada di YouTube sebagai private terjadwal;
  thumbnail/sinkron jadwal menyusul sesudah aktif lagi — periksa
  jadwalnya tidak terlewat.

## Review fixer link-share + RBAC (2026-12-22)

- **Probe pembuatan tugas belum memeriksa canDownload/MIME.**
  `probeDriveLinks` hanya menolak link privat/halaman peringatan;
  file dengan `canDownload=false` (jalur API key) atau MIME yang
  jelas bukan video (video) / bukan JPEG-PNG-GIF (thumbnail) tetap
  lolos pembuatan tugas dan baru ditolak worker saat upload
  (perlu_perhatian/gagal dengan pesan jelas). Perketat probe agar
  penolakan definitif itu muncul di form, saat menyentuh alur
  pembuatan tugas lagi.
- **Dokumen desain/rencana historis belum diperbarui.**
  `docs/2026-12-22-awanplod-design.md` dan
  `docs/2026-12-22-awanplod-plan.md` masih menggambarkan keadaan
  sebelum perubahan link berbagi Drive + RBAC 1 akun = 1 channel;
  acuan perilaku sekarang adalah README + known-issues ini. Tandai
  kedua dokumen itu historis atau perbarui bila kelak dijadikan
  acuan lagi.

## Link berbagi Drive (2026-12-22, sesudah v0.1)

- **Jalur fallback usercontent tidak resmi.** Endpoint
  `drive.usercontent.google.com/download` bukan API terdokumentasi:
  Google bisa mengubah perilaku/redirect-nya, membatasi kuota unduhan
  per file (halaman peringatan HTML, ditolak bersih sebagai
  perlu_perhatian), atau menolak Range untuk file tertentu. Jalur
  utama yang didukung adalah Drive API + API key; fallback hanya
  jaring pengaman bila API key belum diisi/ditolak. Belum terverifikasi
  ke Google asli (tidak ada link/file uji live): bentuk persis respons
  file besar, resource key, dan kuota unduhan perlu uji live video
  kecil terjadwal sebelum percaya penuh.
- **MIME fallback bisa application/octet-stream** bila nama file tanpa
  ekstensi dikenal; worker menerimanya dan membiarkan YouTube menilai
  isi. Thumbnail wajib magic bytes JPEG/PNG/GIF (MIME dari magic
  bytes, bukan header).
- **md5 hanya dari jalur API key.** Fallback tidak menyediakan md5,
  jadi verifikasi hash dilewati (dicatat di log), sama seperti resume
  dari offset >0.
- **File yang pengaturan berbaginya diubah jadi privat di tengah
  antre** gagal perlu_perhatian saat worker mengambilnya; perbaiki
  berbagi lalu Ulangi (upload lanjut dari offset sesi).

## Task 2 (2026-12-22)

- **Revoke saat putus bisa berdampak ke grant akun yang sama.**
  Memutuskan channel menghapus token lokal lalu revoke ke Google
  best-effort, kecuali refresh token yang sama masih dipakai baris lain
  (akun brand multi-channel dari satu penautan — itu sudah dijaga).
  Bila akun Google yang sama menautkan channel dan Drive terpisah,
  revoke satu grant berpotensi ikut mematikan grant lain di sisi Google;
  status tautan lain akan menunjukkan perlu tautkan ulang saat dicek.
  Belum terverifikasi ke Google asli (tidak ada kredensial uji).
- ~~**Origin publik belum dipin (Task 6).**~~ Selesai Task 6:
  `AWANPLOD_PUBLIC_ORIGIN` (tervalidasi di config, terpasang di
  `compose.yaml` ke `https://awanplod.awanservers.com`) memin origin
  Redirect URI OAuth; Host request diabaikan bila terisi. Tanpa env
  itu origin tetap diturunkan dari Host request seperti semula.
- ~~**Identitas akun pada cek Drive belum diverifikasi cocok.**~~ Moot: tautkan Drive dihapus (link berbagi), tidak ada cek Drive lagi.
  `handleCheckDrive` memperbarui email/nama/permissionId dari
  `about.get` apa adanya tanpa memastikan identitas itu sama dengan
  yang tersimpan. Bila refresh token suatu saat ternyata milik akun
  lain, identitas baris berubah diam-diam alih-alih berstatus perlu
  tautkan ulang. Tambahkan cek kecocokan (permissionId, fallback email)
  saat menyentuh alur Drive lagi.
- ~~**Worker Task 4 wajib lewat jalur refresh yang sama.**~~ Selesai
  Task 4: jalur refresh dipindah ke `internal/googleauth` dan dipakai
  bersama halaman panel + worker (validasi scope + rotasi tersimpan).
- **Ganti `AWANPLOD_SECRET` = isi ulang + tautkan ulang.**
  Client Secret dan refresh token terenkripsi kunci turunan secret itu;
  menggantinya membuat nilai lama tidak bisa dibuka (status perlu
  tautkan ulang, secret diisi ulang di Pengaturan). Ini disengaja,
  bukan bug; rotasi kunci tanpa tautkan ulang di luar scope v0.1.

## Task 1 (review 2026-12-22)

- **HSTS belum dipasang.** Header `Strict-Transport-Security` hanya masuk
  akal bila aplikasi selalu di belakang TLS; putuskan saat deploy reverse
  proxy (Task 6), jangan dipasang membabi buta untuk akses HTTP lokal.
- **Cookie belum memakai prefix `__Host-`.** Prefix itu mewajibkan
  `Secure` + `Path=/` + tanpa `Domain`; bentrok dengan akses HTTP lokal
  tanpa TLS. Pertimbangkan saat deploy HTTPS final.
- **`CreateFirstAdmin` belum `BEGIN IMMEDIATE`.** Transaksi SQLite bawaan
  deferred; saat ini aman karena satu koneksi (`SetMaxOpenConns(1)`) dan
  setup diserialkan mutex, tetapi bila kelak koneksi ditambah, ubah ke
  `BEGIN IMMEDIATE` agar cek+insert admin pertama tetap atomik.
- **DSN SQLite dari path apa adanya.** `DATA_DIR` yang mengandung karakter
  khusus URI (`?`, `#`) bisa merusak DSN `file:...`. Escape path saat
  membangun DSN bila direktori data kelak bisa dipilih bebas.
- **Sesi kedaluwarsa belum disapu berkala.** Baris sesi kedaluwarsa hanya
  dihapus saat tokennya dipakai lagi; sapuan berkala menyusul bila tabel
  sesi terbukti tumbuh.
- **Konkurensi argon2id global belum dibatasi.** Rate limit membatasi per
  IP+nama pengguna (login) dan setup diserialkan, tetapi penyerang dari
  banyak IP/nama bisa menjalankan banyak verifikasi argon2id bersamaan.
  Semaphore global menyusul bila beban nyata menuntut.
- **`makeRoomLocked` memindai 10 ribu entri di bawah mutex saat map
  limiter penuh.** Setiap kunci baru saat map mencapai
  `maxLimiterEntries` (10000) menyapu lalu memindai seluruh map mencari
  entri eviksi sambil memegang mutex limiter, sehingga `Reserve` lain
  ikut menunggu. Aman secara fungsi (lockout tidak tereviksi), hanya
  biaya latensi saat banjir kunci; ganti dengan struktur eviksi yang
  lebih murah (mis. sampling/heap) bila terbukti terasa.

## Task 3 (2026-12-22) — keputusan tugas & antrean

- **Operator hanya melihat tugasnya sendiri** (admin semua); detail/
  tindakan atas tugas operator lain dijawab 404 agar keberadaannya
  tidak bocor. Operator tetap 403 di Channel/Drive/Pengaturan.
- **Duplikat channel + file Drive** ditolak selama tugas lama
  antre/diproses/selesai/perlu_perhatian. Sejak fixer Task 3 kuncinya
  snapshot `youtube_channel_id` di tugas (migrasi v4, backfill dari
  channel tertaut), jadi duplikat tetap ditolak sesudah channel
  diputus lalu ditautkan ulang sebagai baris baru; indeks lama
  (channel_id, file) dipertahankan untuk snapshot kosong. Sesudah
  **gagal/dibatalkan**, file yang sama boleh dibuatkan tugas baru;
  mengulangi tugas gagal lama sesudah itu akan ditolak sebagai
  duplikat. Tugas yang sudah yatim **sebelum** v4 snapshot-nya kosong:
  tidak bisa dikenali untuk anti-duplikat/penyambungan kembali —
  jalan keluarnya batalkan (bila belum ber-video) lalu buat baru.
- **Membuat/mengulangi tugas atomik di store.** Insert hanya masuk
  bila channel+Drive masih ada dan terhubung pada saat penulisan
  (INSERT ... SELECT); RetryTask hanya bila kedua tautan tidak NULL,
  terhubung, dan jadwal masih ≥60 menit lagi — semua dalam satu
  UPDATE bersyarat. Putus tautan yang balapan dengan submit/ulangi
  dijawab konflik 409/400 yang jelas (`ErrLinkNotConnected`/
  `ErrTaskNotEligible`), bukan 500/galat FK. Membuat tugas tetap
  ditolak di form bila pilihan tidak terhubung; `perlu_perhatian`
  karena tautan putus hanya muncul bila tautan diputus sesudah tugas
  dibuat.
- **Tugas yatim disambung kembali saat tautan yang sama ditautkan
  ulang** (channel: `youtube_channel_id` cocok; Drive: permissionId
  cocok, email hanya cadangan bila salah satu permissionId kosong —
  email sama tetapi permissionId beda tidak menyambung). Berlaku untuk
  tugas antre/gagal/perlu_perhatian dalam transaksi penautan.
  `perlu_perhatian` yang kedua tautannya lengkap+terhubung dan
  jadwalnya masih layak langsung kembali antre; yang belum tetap
  perlu_perhatian dengan pesan jalan keluar dan tombol Ulangi yang
  berfungsi sesudah jadwal/tautan lain diperbaiki. Tugas **gagal**
  disambung tetapi tidak diantrekan otomatis (tetap keputusan manual
  lewat Ulangi), dan putus tautan tidak mengubah status gagal menjadi
  perlu_perhatian. Riwayat selesai/dibatalkan tidak disambung.
- **Lead time 60 menit** berlaku saat membuat, mengedit jadwal, dan
  mengulangi tugas gagal/perlu_perhatian; jadwal juga dibatasi
  maksimal 2 tahun ke depan. Edit jadwal tidak mengubah status.
  Batal hanya sebelum ada `youtube_video_id` (video sudah di YouTube
  tidak bisa dibatalkan dari panel), tetapi edit jadwal tugas
  gagal/perlu_perhatian ber-video tetap boleh agar tidak buntu.
  Transisi atomik di store agar kalah balapan dengan worker bersih.
- **Total tag dihitung gaya YouTube:** cap 500, tag ber-spasi +2 untuk
  tanda kutip pembungkus. Judul/tag menolak baris baru/karakter
  kontrol. Polling dashboard jalan juga saat daftar kosong dan
  membersihkan error lama dari baris saat server mengosongkannya.
- **Worker Task 4 (terimplementasi):** tugas yang diulangi bisa sudah punya
  `youtube_video_id` (mis. gagal saat memasang thumbnail) — worker
  wajib melanjutkan dari tahap thumbnail, bukan mengupload ulang
  video yang sama, dan menyinkronkan jadwal panel terbaru ke YouTube
  bila jadwal diedit sesudah video terupload. Jadwal yang menjadi
  lewat/mepet selagi antre ditahan worker (`perlu_perhatian`), sesuai
  desain. Tugas yang sedang diproses (mengambil/mengupload/
  memasang_thumbnail) saat tautannya diputus tidak diubah statusnya
  oleh putus tautan; worker wajib gagal bersih ke gagal/
  perlu_perhatian bila channel_id/drive_account_id-nya NULL, sesudah
  itu penyambungan kembali di atas berlaku.

## Task 4 (2026-12-22) — worker streaming

- **Verifikasi md5 hanya untuk streaming utuh dari byte 0 dalam satu
  jalan.** Hash dihitung dari potongan yang diakui Google, jadi kirim
  ulang chunk tidak dobel; tetapi resume dari offset >0 (restart/
  ulangi) membuat hash parsial sehingga verifikasi dilewati dan
  dicatat di log, tidak diklaim cocok. Md5 tidak cocok sesudah video
  tercatat = perlu_perhatian (video tidak dihapus otomatis; periksa
  di Studio).
- **URI sesi resumable tersimpan terenkripsi** (konteks secretbox
  `upload-session-uri`), tidak masuk struct tugas tampilan/log/HTML.
  Batal saat proses menghapus URI lokal dan meninggalkan sesi di
  Google (API tidak bisa membatalkannya; sesi kedaluwarsa sendiri).
  Balapan chunk final vs batal: video yang terlanjur ada dicatat dan
  tugas menjadi perlu_perhatian, bukan dibatalkan diam-diam.
- **Satu proses server diasumsikan.** Klaim antre atomik mencegah
  dobel klaim, tetapi reconcile saat boot mengembalikan semua tugas
  status proses ke antrean; menjalankan dua instance AwanPlod di
  database yang sama bisa saling merebut tugas proses. v0.1 memang
  satu container.
- **Sinkron jadwal memakai videos.update part=status saja**
  (privacyStatus private + publishAt + deklarasi made-for-kids/
  sintetis dikirim ulang). Field status lain yang mungkin diubah
  user di Studio (license, embeddable) tidak dibaca dulu; bila
  Google meresetnya saat update, itu belum terverifikasi ke API asli
  (semua uji mock httptest, tanpa kredensial Google).
- **URI sesi https dari header Location Google dipercaya** (http
  hanya loopback untuk mock). Header Authorization ikut terkirim ke
  URI itu sesuai protokol resumable; host tidak dipin ke
  googleapis.com agar perubahan host sesi Google tidak mematahkan
  upload.
- **Access token di-refresh proaktif tiap 45 menit + reaktif sesudah
  401** (query offset dulu sebelum kirim ulang chunk), karena upload
  1 GB+ bisa melewati umur token ±1 jam. Belum terverifikasi live.
- **Attempts menghitung kegagalan beruntun tanpa kemajuan**: offset
  maju / thumbnail terpasang / jadwal tersinkron meresetnya, jadi
  upload panjang yang sesekali putus tidak kehabisan batas retry.
- **Chunk final dijaga margin 5 menit sebelum publishAt terikat sesi**
  (fixer Task 4, mayor M1): tepat sebelum PUT chunk final — satu-
  satunya PUT pencipta video — worker memeriksa jam terhadap
  `synced_publish_at`. Sudah lewat/di dalam margin dan beda dari
  jadwal tugas (edit mundur selagi antre + upload lambat): sesi
  dibuang, upload mulai sesi baru berjadwal tugas (byte sesi lama
  tidak dipakai lagi, jadi ada biaya upload ulang). Sama dengan
  jadwal tugas (upload lambat melewati jadwalnya sendiri): ditahan
  perlu_perhatian minta edit jadwal, sesi tidak diselesaikan.
  Margin 5 menit dipilih agar PUT final 8 MiB di uplink lambat
  (±256 kbps ≈ 4,4 menit) + sinkron/thumbnail masih muat; tugas yang
  selesai upload ≥5 menit sebelum tayang tidak terganggu. Sisa
  risiko yang tidak bisa dihapus cek di hulu: PUT final yang
  berjalan lebih lama dari margin, selisih jam server vs Google, dan
  video yang sudah terlanjur ada dari jalan sebelumnya (ack chunk
  final hilang / semua byte sudah diakui) — untuk yang terakhir
  finalize menyinkronkan secepatnya dan memperingatkan jujur video
  bisa/mungkin sempat tayang pada jadwal lama, bukan selesai
  diam-diam. Peringatan itu berstatus perlu_perhatian; mengulangi
  menandainya selesai, tetapi Ulangi tetap mensyaratkan jadwal
  ≥60 menit lagi, jadi jadwal yang lebih mepet harus diedit dulu.
- **PUT sesi resumable tidak mengikuti redirect** (fixer Task 4):
  308 Resume Incomplete + Location diperlakukan sebagai jawaban
  protokol (offset dari header Range), bukan redirect untuk diikuti
  dengan body chunk terkirim ulang. Unduh Drive tetap mengikuti
  redirect seperti biasa.
- **Retry-After Google dihormati terbatas** (fixer Task 4): header
  diparse (detik/tanggal HTTP, maks 24 jam) dan menentukan
  `next_attempt_at` bila lebih lama dari backoff, dibatasi 1 jam
  per percobaan (petunjuk baru diterima pada percobaan berikut bila
  Google masih membatasi). Di dalam pump, Retry-After ≤30 detik
  ditiduri di tempat; lebih lama tugas kembali antre agar worker
  tunggal tidak terblokir.
- **Progress ulangi dipertahankan** (fixer Task 4): Ulangi manual
  dan sambung-otomatis tidak lagi mereset progress ke 0 bila offset
  sesi/video sudah ada (dihitung dari offset/ukuran, video = 100).
  Progress tetap kembali 0 bila sesi memang dibuang (kedaluwarsa/
  jadwal terikat lewat) karena upload benar-benar mulai dari awal.

## Task 5 (2026-12-22) — QA menyeluruh

- **Menu user operator yang hilang sudah dibuat** (buat/reset sandi/
  hapus operator + ganti kata sandi sendiri di Pengaturan), bersama
  halaman 404 Bahasa Indonesia, favicon, konfirmasi tindakan
  destruktif, progress bar yang sebelumnya diblokir CSP inline style,
  tanggal Bahasa Indonesia (Des/Agu/Okt), dan ID Drive polos minimal
  20 karakter. QA lokal tanpa Google asli: channel/Drive/tugas contoh
  di-seed ke database sementara untuk visual; alur OAuth hanya dicek
  sampai redirect ke accounts.google.com.
- **Lupa kata sandi admin tidak ada jalur pemulihan di panel.**
  Setup hanya terbuka selama nol pengguna, jadi menghapus baris admin
  saja tidak membuka setup ulang bila operator masih ada. Pemulihan
  lewat akses server/database, didokumentasikan di README Task 6:
  promosikan operator yang sandinya diketahui jadi admin, atau hapus
  semua user (`PRAGMA foreign_keys=ON`) lalu setup ulang —
  tugas/channel/Drive/kredensial tetap ada, operator dibuat ulang.
  Jalur reset lewat env/CLI di luar scope v0.1.
- **Screenshot QA memakai data contoh lokal** berlabel "(contoh)" di
  `docs/screenshots/`; bukan data produksi dan tokennya dummy.

## Task 6 (2026-12-22) — Docker + README deploy

- **Image Docker belum pernah dibangun.** VM pengembangan tidak punya
  Docker/podman, jadi `Dockerfile`/`compose.yaml` baru terverifikasi
  sejauh: binary statis yang sama persis dengan perintah build di
  Dockerfile jalan sebagai UID 10001 (non-root) dengan env compose —
  healthz 200, setup admin, login, restart data persisten, Redirect
  URI terpaku origin pin walau Host asing — dan YAML compose valid.
  Build image + healthcheck container pertama kali terbukti saat
  deploy ke VPS; perhatikan keluaran `docker compose up --build`
  pertama itu (termasuk ketersediaan tag `golang:1.27.5-alpine`).
- **Minor Task 5 selesai sekalian:** 404 saat login `no-store`, URL
  aset statis ber-sidik-jari isi (`?v=...`, cache immutable), teks
  konfirmasi + flash hapus operator menyebut tugas antre tetap jalan.
- **HSTS/`__Host-` cookie tetap belum dipasang** (catatan Task 1):
  TLS diakhiri reverse proxy; putuskan sesudah deploy HTTPS final
  terbukti, jangan membabi buta untuk akses HTTP lokal.
- **Validasi `AWANPLOD_PUBLIC_ORIGIN` belum menolak host tepi**
  (fixer Task 6): path/query/fragment/userinfo/garis bawah/port di
  luar jangkauan ditolak, tetapi label host yang janggal (titik
  ganda/di awal/di akhir, strip di awal/akhir label, host satu label
  atau IP) dan skema `http`/port bawaan eksplisit (`:443`) masih
  lolos config — sebagian disengaja untuk akses lokal
  (`http://localhost:8080`). Nilai salah ketik semacam itu baru
  gagal belakangan (Redirect URI tidak cocok di Google), bukan saat
  start. Ini env yang diisi admin sendiri, bukan input penyerang;
  perketat validasi label host bila kelak origin bisa diisi pihak
  lain atau terbukti membingungkan saat deploy.
