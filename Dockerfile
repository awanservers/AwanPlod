# syntax=docker/dockerfile:1
# ─── Stage 1: build binary Go murni ──────────────────────────────────
# SQLite yang dipakai modernc.org/sqlite (pure Go), jadi CGO mati dan
# binary statis: tidak butuh libc/toolchain di image runtime.
FROM golang:1.27.5-alpine AS build

WORKDIR /src

# Modul dulu agar layer unduhan ke-cache selama go.mod/go.sum tidak berubah.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" \
      -o /out/awanplod ./cmd/awanplod

# ─── Stage 2: runtime ramping ────────────────────────────────────────
FROM alpine:3.25

# ca-certificates wajib untuk HTTPS ke Google; tzdata agar TZ
# (mis. Asia/Jakarta) dikenali log/jadwal tampilan.
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 awanplod \
    && adduser -S -u 10001 -G awanplod awanplod \
    && mkdir -p /data \
    && chown awanplod:awanplod /data

COPY --from=build /out/awanplod /usr/local/bin/awanplod

# Data (SQLite) di volume /data; sisanya image read-only friendly.
ENV DATA_DIR=/data \
    PORT=8080
VOLUME ["/data"]
EXPOSE 8080

# Non-root (UID/GID numerik agar bisa diverifikasi runAsNonRoot).
USER 10001:10001

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz

ENTRYPOINT ["/usr/local/bin/awanplod"]
