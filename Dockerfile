# =============================================================================
# Dockerfile — PPTX Compressor (web edition) for Azure App Service (Linux).
# =============================================================================
#
# Stage 1 builds a static, CGo-free binary and runs the test suite (a failing
# test fails the image build). Stage 2 is a small Debian image with ffmpeg
# (needed for MP4 video compression; the engine finds it on PATH) running the
# binary as a non-root user on port 8080.
#
#   docker build -t pptxc .
#   docker run --rm -p 8080:8080 -e COOKIE_SECURE=false pptxc
#   -> http://localhost:8080
# =============================================================================

# ---- build -------------------------------------------------------------------
FROM golang:1.25-bookworm AS build
WORKDIR /src

# ffmpeg lets the video tests that need it run instead of skipping.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg \
 && rm -rf /var/lib/apt/lists/*

# Download modules first so this layer is cached between code changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go vet ./... \
 && go test ./... \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/pptx-compressor-web .

# ---- runtime -----------------------------------------------------------------
FROM debian:bookworm-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /app --shell /usr/sbin/nologin app \
 && mkdir -p /app /tmp/pptxc \
 && chown app:app /tmp/pptxc

COPY --from=build /out/pptx-compressor-web /app/pptx-compressor-web

USER app
WORKDIR /app
ENV PORT=8080 \
    WORK_DIR=/tmp/pptxc
EXPOSE 8080

# Docker-level health check (App Service uses its own probe on /healthz).
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
  CMD ["/app/pptx-compressor-web", "-healthcheck"]

ENTRYPOINT ["/app/pptx-compressor-web"]
