# AwanPlod

Webapp auto-upload video terjadwal ke YouTube dari link berbagi Google Drive.

## Fitur

- Tugas per video: metadata, thumbnail, playlist, jadwal tayang.
- Streaming Drive ke YouTube tanpa menyimpan file utuh di server.
- RBAC: 1 akun terikat 1 channel.

## Tech Stack

- Go, `html/template`
- SQLite (`modernc.org/sqlite`)
- YouTube Data API v3
- Docker

## Jalan dengan Docker

```sh
cp .env.example .env
# isi AWANPLOD_SECRET di .env (openssl rand -hex 32)
docker compose up -d --build
```

Panel di `http://127.0.0.1:8080`. Env wajib hanya `AWANPLOD_SECRET`;
opsional `AWANPLOD_PUBLIC_ORIGIN` (mis. `https://example.com`),
`TRUST_PROXY`, `PORT`, `DATA_DIR`.

## Dokumentasi

- [Desain](docs/2026-12-22-awanplod-design.md)
- [Rencana pembangunan](docs/2026-12-22-awanplod-plan.md)
- [Known issues](docs/known-issues.md)

Panduan proyek Google Cloud ada di panel: Pengaturan, Panduan Google Cloud.

## License

[MIT](LICENSE)
