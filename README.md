# AwanPlod

Jembatan unggah video terjadwal: file yang sudah ada di Google Drive
dialirkan per potongan (tanpa disimpan utuh di server) ke YouTube sebagai
unggahan privat terjadwal (`private` + `publishAt`), lalu tayang otomatis
sesuai jadwal dan tampil sebagai *Scheduled* di YouTube Studio.

Alurnya: Muse produksi mengunggah file konten ke Google Drive dan
membagikannya sebagai **Siapa saja yang memiliki link** (anyone with
the link), masuk ke panel AwanPlod dengan akunnya (satu akun terikat
tepat satu channel), lalu membuat satu tugas per video
(link Drive video/thumbnail, judul, deskripsi, tag, kategori,
deklarasi made-for-kids + konten sintetis/AI, jadwal tayang). AwanPlod
yang mengurus streaming Drive → YouTube sampai selesai, termasuk
melanjutkan dari offset terakhir bila server/container restart di tengah
jalan. Desain lengkap: `docs/2026-12-22-awanplod-design.md`.

Batasan yang disengaja:

- **Draft sejati tidak bisa dibuat API resmi YouTube** (draft adalah
  wizard Studio yang belum selesai). Karena itu hasilnya **terjadwal**:
  private + jadwal tayang. Jadwal bisa digeser/dibatalkan lagi di
  YouTube Studio. Privacy tidak bisa dipilih pengguna.
- File video tidak pernah disimpan utuh di disk server; buffer hanya
  ±8–16 MB di memori. Bandwidth tetap lewat server dua arah
  (Drive → server → YouTube).
- Satu worker: tugas diupload satu per satu (FIFO), bukan paralel.
- Kuota bawaan proyek Google Cloud: **100 upload/hari**, dipakai bersama
  semua channel dalam proyek itu. Kuota habis membuat tugas berstatus
  perlu perhatian, tidak di-retry membabi buta.

Status: v0.1 Task 1–6 selesai (fondasi/auth, OAuth channel, tugas,
worker streaming, QA + screenshot di `docs/screenshots/`, Docker +
panduan deploy ini), lalu Drive diganti mode link berbagi saja
(2026-12-22): tidak ada tautkan akun Drive / scope Drive; file wajib
anyone-with-link, diambil lewat Drive API + API key atau fallback
endpoint publik usercontent. Lalu RBAC (2026-12-22): 1 akun = 1
channel, history/log per akun, penautan dua jalur (pengguna sendiri
atau admin memasangkan ke akun tujuan). Belum pernah diuji ke Google asli (semua uji Google
memakai mock) dan belum dideploy ke VPS; image Docker juga belum pernah
dibangun di mesin pengembangan (tidak ada Docker di sana) — pembangunan
image pertama terjadi saat deploy, jadi perhatikan keluaran
`docker compose up --build` pertama itu.

## Deploy Docker di VPS

Prasyarat: Docker Engine + plugin Compose di VPS, domain
`awanplod.awanservers.com` mengarah (DNS A/AAAA) ke VPS, dan reverse
proxy di host yang sama untuk TLS (contoh di bawah).

```sh
# Salin folder proyek ini ke VPS, lalu di folder itu:
cp .env.example .env
openssl rand -hex 32   # tempel hasilnya sebagai AWANPLOD_SECRET di .env
                       # (kosong = compose menolak start; nilai contoh
                       # placeholder juga ditolak aplikasi)
docker compose up -d --build
docker compose ps      # tunggu status (healthy)
curl http://127.0.0.1:8080/healthz
```

Panel hanya bind ke `127.0.0.1:8080`; akses publik lewat reverse proxy.
Sesudah container healthy, **segera buat akun admin pertama**: kunjungan
pertama diarahkan ke halaman setup, dan siapa pun yang membuka panel
lebih dulu bisa mengklaimnya. Cara aman: buat admin lewat SSH tunnel
sebelum reverse proxy/DNS dibuka ke publik —

```sh
ssh -L 8080:127.0.0.1:8080 user@vps
# lalu buka http://localhost:8080 di browser sendiri, buat admin
```

— baru aktifkan reverse proxy. Sesudah admin dibuat, halaman setup
tertutup dan masuk lewat `/login`.

Update versi berikutnya: salin kode baru ke VPS lalu
`docker compose up -d --build` lagi. Data di volume `awanplod-data`
(user, channel, antrean tugas) tetap utuh; tugas yang sedang
diupload dilanjutkan dari offset tersimpan.

### Reverse proxy + TLS

Contoh Caddy (TLS otomatis, header `X-Forwarded-*` dipasang Caddy):

```
awanplod.awanservers.com {
    reverse_proxy 127.0.0.1:8080
}
```

Contoh Nginx (sertifikat urus sendiri, mis. Certbot):

```nginx
server {
    listen 443 ssl;
    server_name awanplod.awanservers.com;
    # ssl_certificate ...; ssl_certificate_key ...;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

Syaratnya:

- `TRUST_PROXY=true` (sudah di `compose.yaml`) hanya benar karena
  satu-satunya jalan masuk adalah reverse proxy tepercaya di host yang
  sama dan port aplikasi bind localhost. Proxy wajib menulis
  `X-Forwarded-For`/`X-Forwarded-Proto` dari yang ia lihat sendiri
  (menimpa atau append di belakang nilai kiriman klien — yang dipakai
  AwanPlod hanya entri terakhir yang valid). Proxy yang meneruskan
  header klien apa adanya tidak aman untuk mode ini.
- `AWANPLOD_PUBLIC_ORIGIN=https://awanplod.awanservers.com` (sudah di
  `compose.yaml`) memin Redirect URI OAuth ke origin itu, tidak
  mengikuti Host request yang datang.
- Halaman publik `https://awanplod.awanservers.com/about`, `/privacy`,
  `/terms` harus bisa dibuka tanpa login sebelum mengisi Branding
  Google di bawah.

## Konfigurasi (environment)

| Variabel                  | Wajib | Default  | Keterangan                                                                 |
|---------------------------|-------|----------|----------------------------------------------------------------------------|
| `AWANPLOD_SECRET`         | ya    | —        | Kunci enkripsi token + sesi, minimal 32 karakter.                          |
| `AWANPLOD_PUBLIC_ORIGIN`  | tidak | —        | Pin origin publik persis `skema://host[:port]`, mis. `https://awanplod.awanservers.com`, untuk Redirect URI OAuth. Tanpa ini origin diturunkan dari Host request. |
| `TRUST_PROXY`             | tidak | `false`  | Percaya `X-Forwarded-For`/`X-Forwarded-Proto` dari reverse proxy (syarat di atas). |
| `PORT`                    | tidak | `8080`   | Port HTTP di dalam container/host.                                         |
| `DATA_DIR`                | tidak | `./data` | Direktori data; database SQLite `awanplod.db` di dalamnya. Di Docker `/data` (volume). |
| `AWANPLOD_ENV`            | tidak | —        | Isi `test` hanya untuk pengujian otomatis (secret boleh kosong). Jangan dipakai di produksi. |

`TRUST_PROXY=true` **hanya** bila AwanPlod hanya bisa diakses lewat satu
hop reverse proxy tepercaya dan port aplikasi tidak terbuka langsung ke
internet. Dengan `true`, entri terakhir `X-Forwarded-For` dipakai untuk
rate limit login (klien berbeda di belakang proxy yang sama tidak saling
mengunci akun) dan entri terakhir `X-Forwarded-Proto: https` membuat
cookie `Secure`. Rantai proxy multi-hop tidak didukung: entri terakhir
saat itu adalah IP hop sebelumnya, sehingga klien di belakangnya berbagi
satu kunci rate limit (fail-closed: bisa saling mengunci, tidak bisa
melewati batas). Bila aplikasi bisa diakses langsung, jangan aktifkan:
klien bisa memalsukan header itu untuk melewati rate limit.

Di Docker, container jalan sebagai user non-root UID/GID 10001 dan
filesystem-nya read-only selain volume `/data` (lihat `compose.yaml`).
Volume bernama otomatis dimiliki UID itu; bila mengganti volume dengan
bind mount folder host, foldernya harus bisa ditulis UID 10001
(`chown 10001:10001 folder`).

## Google Cloud: proyek khusus AwanPlod

AwanPlod memakai **proyek Google Cloud-nya sendiri, terpisah dari
AwanStream**: kredensial, Branding, dan halaman publiknya milik AwanPlod
sendiri. Satu proyek ini dipakai semua channel yang ditautkan (satu
Client ID/Secret untuk semuanya; channel boleh beda-beda akun Google;
kuota 100 upload/hari berbagi per proyek). File Drive tidak ditautkan:
diambil dari link berbagi anyone-with-link, jalur utamanya Drive API
dengan API key proyek yang sama.

Urutan yang aman: domain + TLS di atas hidup dulu, baru langkah Google
ini, dan **Publish ke Production sebelum menautkan channel**.

1. Buat proyek Google Cloud baru khusus AwanPlod.
2. Aktifkan dua API di proyek itu: **YouTube Data API v3** dan
   **Google Drive API**.
3. Pertama kali membuka **Google Auth Platform**, selesaikan tahap
   awal **Get Started** lebih dulu sebelum menu lain:
   - **App Name**: `AwanPlod`
   - **User support email**: email yang bisa dihubungi pengguna
     aplikasi ini.
   - **Audience**: pilih **External**. **Jangan pilih Personal**
     (hanya akun pembuat proyek yang bisa memberi otorisasi, jadi
     channel akun Google lain tidak akan bisa ditautkan) dan jangan
     pilih Internal (hanya untuk organisasi Google Workspace).
     Pilihan Audience ini **sekali dipilih tidak bisa diubah**, jadi
     pastikan External sebelum lanjut.
   - **Contact Information**: email pengembang yang bisa dihubungi
     Google soal proyek ini.

   Selesaikan Get Started sampai tuntas, baru lanjut ke Branding dan
   seterusnya di bawah.
4. Di **Google Auth Platform → Branding**, isi persis:
   - Nama aplikasi: `AwanPlod`
   - Homepage: `https://awanplod.awanservers.com/about`
   - Privacy policy: `https://awanplod.awanservers.com/privacy`
   - Terms of service: `https://awanplod.awanservers.com/terms`
   - Authorized domain: `awanservers.com` (domain utama, **bukan**
     subdomain `awanplod.awanservers.com`)

   Domain itu harus terverifikasi kepemilikannya (Search Console) oleh
   akun yang mengelola proyek; selesaikan verifikasi bila diminta.
5. Di **Google Auth Platform → Data access**, tambahkan scope persis
   tiga ini (hanya YouTube; tidak ada scope Drive):
   - `https://www.googleapis.com/auth/youtube.upload`
   - `https://www.googleapis.com/auth/youtube.force-ssl`
   - `https://www.googleapis.com/auth/youtube.readonly`
6. Di **Google Auth Platform → Audience**, **Publish aplikasi ke
   Production**. Ini wajib sebelum menautkan: selama masih mode
   Testing, izin/refresh token penautan kedaluwarsa dalam 7 hari dan
   channel harus ditautkan ulang terus. **Jangan submit verifikasi
   Google** — proyek ini dipakai sendiri; saat menautkan channel,
   klik lewat layar peringatan aplikasi belum terverifikasi (batas
   100 pengguna untuk aplikasi belum terverifikasi).
7. Di **Google Auth Platform → Clients**, buat OAuth client jenis
   **Web application** dengan Authorized redirect URI persis:

   ```
   https://awanplod.awanservers.com/oauth/callback
   ```

   (Panel juga menampilkan Redirect URI ini di halaman Pengaturan;
   samakan persis, termasuk skema https dan tanpa garis miring akhir.)
   Client Secret hanya ditampilkan sekali saat client dibuat — simpan
   di password manager saat itu juga.
8. Buat **API key** di proyek Google yang sama (Google Cloud Console
   → APIs & Services → Credentials → Create credentials → API key),
   lalu **batasi (restrict) API key itu hanya untuk Google Drive
   API**. API key ini jalur utama mengambil file dari link berbagi
   Drive; tanpa API key AwanPlod memakai endpoint publik usercontent
   yang lebih rawan kuota unduhan/halaman peringatan Google.
9. Masuk panel sebagai admin → **Pengaturan**, tempel Client ID +
   Client Secret, simpan; lalu tempel API key Drive pada form **API
   Key Google Drive**, simpan. Keduanya tersimpan terenkripsi
   (AES-256-GCM) dan tidak pernah ditampilkan kembali.

## Menautkan channel YouTube

Saat menautkan, Google bisa menampilkan layar peringatan bahwa
aplikasinya belum terverifikasi — itu wajar untuk proyek sendiri yang
belum melalui proses verifikasi Google, dan bukan tanda penautan
gagal. Pastikan nama aplikasi yang ditampilkan memang AwanPlod dan
akun Google yang masuk adalah akun pemilik channel yang mau
ditautkan, lalu ikuti petunjuk di layar Google itu untuk melanjutkan
ke persetujuan izin.

- **Satu akun AwanPlod terikat tepat satu channel** (ditegakkan
  database + server, bukan cuma tampilan). Akun yang sudah punya
  channel tidak bisa ditimpa channel lain; channel yang sudah
  dimiliki akun lain tidak bisa diambil. Untuk mengganti channel,
  admin memutuskan ikatan lama dulu.
- **Dua jalur penautan** (channel boleh beda-beda akun Google):
  pengguna menautkan channel-nya sendiri sesudah masuk (**Channel**
  → *Tautkan Channel Saya*), atau admin menautkan lalu
  memasangkannya ke akun tujuan yang dipilih di halaman Channel
  (akun tujuan terikat server-side di state OAuth, tidak bisa
  dimanipulasi dari callback). Admin juga bisa menautkan untuk
  akunnya sendiri. Log aktivitas mencatat siapa yang menautkan.
- Akun Google yang mengelola lebih dari satu channel (brand)
  ditolak dengan pesan jelas — masuk ke Google sebagai channel
  tujuan saja, karena AwanPlod tidak menebak channel mana yang
  dimaksud.
- Status koneksi bisa dicek ulang dari halaman Channel (pengguna
  hanya channel miliknya). Memutuskan ikatan khusus admin
  (halaman Channel atau menu Pengguna): token lokal dihapus dan
  izin dicabut ke Google sebisanya. Tugas antre channel itu
  menjadi *perlu perhatian* sampai channel yang sama ditautkan
  ulang; sesudah ditautkan ulang tugasnya tersambung kembali.

Refresh token channel tersimpan terenkripsi di database.

## File Drive: link berbagi saja

Tidak ada menu/tautan akun Google Drive. File video dan thumbnail
diambil dari **link berbagi** yang ditempel pengguna di form tugas,
dan file wajib dibagikan sebagai **Siapa saja yang memiliki link**
(anyone with the link) — link privat ditolak saat tugas dibuat dengan
pesan jelas. AwanPlod tidak mengakses akun Drive siapa pun.

Jalur unduhan per potongan 8 MiB (resume dari offset YouTube tetap
jalan): utama Drive API dengan API key di Pengaturan (dikirim sebagai
header, bukan URL); bila API key belum diisi/ditolak, fallback
endpoint publik `drive.usercontent.google.com/download`. Halaman
peringatan HTML dari Google (kuota unduhan/link belum publik) selalu
ditolak bersih, tidak pernah diteruskan ke YouTube.

## Akun per channel + alur tugas terjadwal

Admin membuat **satu akun untuk tiap channel/Muse produksi** di menu
**Pengguna → Buat Akun Baru** (peran Pengguna; peran Admin hanya
untuk pengelola panel). Sesudah itu channel ditautkan salah satu
jalur di atas. Pengguna hanya melihat channel, tugas, dan log
akunnya sendiri — form tugasnya terkunci ke channel miliknya — dan
tidak bisa membuka Pengaturan, menu Pengguna, atau kredensial.
Admin melihat semua akun/channel/tugas/log dan bisa menyaring
Beranda + Log per akun/channel, membuat tugas untuk channel mana
pun, mereset kata sandi, memutuskan ikatan channel, serta
menonaktifkan akun: sesi akun itu tercabut, tidak bisa masuk, dan
tugas antre miliknya **ditahan** (worker tidak upload atas nama akun
nonaktif; tugas yang sedang streaming selesai chunk berjalannya lalu
ditahan di batas chunk, sesi upload dipertahankan). Sesudah akun
diaktifkan lagi, tugas yang ditahan kembali antre bila jadwalnya
masih layak. Menghapus akun pengguna tidak menghapus riwayat
tugasnya; channel-nya menjadi belum terikat (admin saja).

Log aktivitas per akun (**Log**) mencatat masuk berhasil/gagal,
tautkan/putus channel, buat/batal/ulangi/edit jadwal tugas, dan
hasil upload selesai/gagal — satu baris bahasa manusia per entri,
tanpa secret/token.

Per video, Muse produksi:

1. Mengunggah file video (dan thumbnail bila ada) ke Google Drive,
   lalu membagikan tiap file sebagai **Siapa saja yang memiliki
   link** dan menyalin link berbaginya.
2. Membuka **Tugas Baru** (channel tujuan terkunci ke channel
   akunnya), mengisi: link Drive video,
   link Drive thumbnail (opsional), judul
   (maksimal 100 karakter), deskripsi, tag (pisahkan koma), kategori,
   deklarasi made-for-kids, deklarasi konten sintetis/AI, dan jadwal
   tayang + zona (WIB/WITA/WIT). Jadwal minimal **60 menit** dari
   sekarang dan maksimal 2 tahun ke depan.
3. Memantau status + progress di Beranda sampai *selesai*; hasil akhir
   ada tautan ke YouTube Studio.

Yang perlu diingat saat menyusun jadwal: upload berjalan satu per satu
dan file 1 GB+ memakan waktu sesuai bandwidth VPS, jadi buat tugas jauh
sebelum jadwal tayangnya dan jangan menumpuk banyak jadwal berdekatan.
Bila giliran upload tiba tetapi jadwal sudah lewat/terlalu mepet
(< 30 menit), tugas **ditahan** berstatus perlu perhatian — tidak
diupload dan tidak tayang langsung; edit jadwalnya lalu ulangi. Tugas
dengan channel + file Drive yang sama tidak bisa dibuat dobel selama
tugas lama masih antre/diproses/perlu perhatian/selesai (sesudah
gagal/dibatalkan, file yang sama boleh dibuatkan tugas baru). Batal
hanya sebelum video terupload. Edit jadwal bisa sebelum upload;
khusus tugas gagal/perlu perhatian yang videonya sudah terupload
(mis. gagal memasang thumbnail), jadwalnya masih boleh diedit di
panel lalu tugas diulangi — worker menyinkronkan jadwal baru itu ke
YouTube. Di luar itu, video yang sudah ada di YouTube dikelola dari
Studio.

## Backup data

Semua keadaan ada di volume `awanplod-data` (database SQLite). Backup
paling aman saat container berhenti, agar file WAL konsisten:

```sh
docker compose stop awanplod
docker run --rm --volumes-from awanplod -v "$PWD:/backup" alpine:3.25 \
  tar czf /backup/awanplod-data-$(date +%F).tar.gz -C /data .
docker compose start awanplod
```

Pulihkan dengan cara sebaliknya — hentikan container, lalu ekstrak
arsip ke volume. Perintah di bawah memverifikasi arsip bisa dibaca
(`tar tzf`) **sebelum** isi volume dihapus: bila arsip rusak atau
salah nama file, perintah berhenti dan data lama tetap utuh.

```sh
docker compose stop awanplod
docker run --rm --volumes-from awanplod -v "$PWD:/backup" alpine:3.25 sh -c \
  "tar tzf /backup/awanplod-data-2026-12-22.tar.gz >/dev/null && rm -rf /data/* && tar xzf /backup/awanplod-data-2026-12-22.tar.gz -C /data && chown -R 10001:10001 /data"
docker compose start awanplod
```

Database berisi token
terenkripsi — tanpa `AWANPLOD_SECRET` yang sama isinya tidak bisa
dipakai, jadi simpan secret itu terpisah di password manager (jangan
hanya di `.env` VPS yang sama).

## Lupa kata sandi admin

Tidak ada jalur pemulihan di panel; pemulihan lewat akses server.
Hentikan container, backup dulu (di atas), lalu ubah database di volume
dengan container sementara (nama volume cek lewat `docker volume ls`,
umumnya `<nama-folder>_awanplod-data`):

```sh
docker compose stop awanplod
# Ganti ganti-dengan-nama-volume dengan nama volume dari docker volume ls.
docker run --rm -it -v "ganti-dengan-nama-volume:/data" alpine:3.25 sh -c \
  "apk add --no-cache sqlite && sqlite3 /data/awanplod.db"
```

Di dalam `sqlite3`, pilih salah satu:

- **Promosikan pengguna** yang kata sandinya masih diketahui menjadi
  admin (semua data utuh; sesudah masuk, ganti kata sandinya di
  Pengaturan dan buat akun baru bila perlu):

  ```sql
  UPDATE users SET role='admin' WHERE username='nama-operator';
  ```

- **Setup ulang dari nol**: hapus semua user, halaman setup terbuka
  lagi untuk membuat admin baru. Tugas/channel/kredensial tetap
  ada; akun pengguna harus dibuat ulang dan riwayat tugas kehilangan
  nama pembuatnya. `PRAGMA foreign_keys=ON` wajib agar sesi ikut
  terhapus bersih:

  ```sql
  PRAGMA foreign_keys=ON;
  DELETE FROM users;
  ```

Keluar (`.quit`), lalu `docker compose start awanplod` dan masuk/setup
segera sebelum orang lain membuka panel.

## Mengganti AWANPLOD_SECRET

Jangan diganti sembarangan. Client Secret Google, refresh token
channel, API key Drive, dan URI sesi upload terenkripsi dengan kunci turunan
secret itu. Menggantinya membuat nilai lama tidak bisa dibuka: sesi
login semua pengguna gugur, kredensial OAuth harus diisi ulang di
Pengaturan, API key Drive diisi ulang, channel harus ditautkan ulang, dan tugas yang
sedang diupload bisa gagal lalu perlu diulangi sesudah tautan pulih.
Data tugas/jadwalnya sendiri tetap ada. Rotasi kunci tanpa tautkan
ulang tidak didukung v0.1.

## Menjalankan lokal (tanpa Docker)

Butuh Go 1.27.5.

```sh
AWANPLOD_SECRET="$(openssl rand -hex 32)" \
  go run ./cmd/awanplod
```

Pola itu membuat secret baru tiap kali jalan (sesi login lama gugur
dan data terenkripsi lama tidak bisa dibuka); untuk pemakaian lokal
yang datanya mau awet, buat satu secret lalu pakai nilai yang sama
setiap kali.

Lalu buka http://localhost:8080 — kunjungan pertama diarahkan ke halaman
setup untuk membuat akun admin pertama. Untuk mencoba penautan Google
dari lokal, daftarkan juga redirect URI lokal
(`http://localhost:8080/oauth/callback`) di OAuth client yang sama, atau
isi `AWANPLOD_PUBLIC_ORIGIN=http://localhost:8080`.

## Tes

```sh
go vet ./...
go test ./... -count=1
```

Tes Google memakai mock `httptest`; tidak ada tes yang menyentuh Google
asli.
