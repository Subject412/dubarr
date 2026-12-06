# syntax=docker/dockerfile:1
#
# Dubarr appliance image. Build from the repository root:
#
#   docker build -f docker/Dockerfile -t dubarr:latest .
#
# Three stages: Vite/TS frontend -> static Go server (CGO off, SPA embedded)
# -> slim runtime with ffmpeg + mkvtoolnix and a PUID/PGID entrypoint. The Go
# stage builds natively for the target platform, so a multi-arch buildx build
# needs no cross toolchains.
#
# The appliance takes no application environment variables: the runtime
# process is started with explicit flags only (--data-dir / --listen). PUID and
# PGID are consumed by the entrypoint to pick the container user's uid/gid.

# --------------------------------------------------------------------------
# Stage 1: frontend build (Vite 8 / TypeScript 7 need a recent Node).
# --------------------------------------------------------------------------
FROM node:24-alpine AS frontend

WORKDIR /build

# Dependencies first so source edits do not invalidate `npm ci`.
COPY frontend/package.json frontend/package-lock.json ./frontend/
RUN cd frontend && npm ci --no-audit --no-fund

# The whole frontend tree (node_modules/dist excluded via .dockerignore), plus
# the embed stub: Vite writes into ../backend/web and emptyOutDir is false, so
# doc.go must already exist there or the embed would lose its Go file.
COPY frontend/ ./frontend/
COPY backend/web/doc.go ./backend/web/doc.go

RUN cd frontend && npm run build

# --------------------------------------------------------------------------
# Stage 2: backend build. modernc.org/sqlite is pure Go, so CGO stays off.
# --------------------------------------------------------------------------
FROM golang:1.27.4-alpine AS backend

WORKDIR /src

ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local

COPY backend/go.mod backend/go.sum ./backend/
RUN cd backend && go mod download

COPY backend/ ./backend/
# Built SPA assets (hashed bundle + index.html) and doc.go from stage 1.
COPY --from=frontend /build/backend/web/ ./backend/web/

ARG VERSION=dev
RUN cd backend && go build -trimpath \
        -ldflags="-s -w -X main.version=${VERSION}" \
        -o /dubarr ./cmd/dubarr

# --------------------------------------------------------------------------
# Stage 3: runtime. Debian slim because mkvtoolnix/ffmpeg are first-class
# packages there; gosu drops privileges after the entrypoint fixes ownership.
# --------------------------------------------------------------------------
FROM debian:bookworm-slim AS runtime

# The slim base sets no locale, and that is the root cause of #308: under a C
# locale `mkvmerge -J` is truncated at the first non-ASCII tag (the Polish
# container title cut the ~2.5 KB identification JSON short), even on v104.
# This ENV is the fix, not cosmetic, so it is hoisted above the install: the
# mkvtoolnix install and its build-time version check below run under it, and
# the RUN proves C.UTF-8 resolves instead of silently falling back to C.
ENV LANG=C.UTF-8 LC_ALL=C.UTF-8

# mkvtoolnix comes from the maintainer's signed repository, not Debian's 74.0.
# The 104.0 pin is the owner's appliance version and stays as version
# provenance, not as the fix — the locale ENV above is what keeps the
# identification JSON complete. Keep ffmpeg on bookworm (5.1). The key
# fingerprint check is deliberate: this is the appliance's only third-party apt
# source, so a swapped key or a dropped version fails the build loudly; bump
# the pin after a lab check, never unpin silently.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl gnupg \
 && install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL https://mkvtoolnix.download/gpg-pub-moritzbunkus.gpg \
      -o /etc/apt/keyrings/mkvtoolnix.gpg \
 && gpg --show-keys --with-colons /etc/apt/keyrings/mkvtoolnix.gpg \
      | awk -F: '/^fpr:/{print $10; exit}' \
      | grep -qx D9199745B0545F2E8197062B0F92290A445B9007 \
 && echo 'deb [signed-by=/etc/apt/keyrings/mkvtoolnix.gpg] https://mkvtoolnix.download/debian/ bookworm main' \
      > /etc/apt/sources.list.d/mkvtoolnix.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
        ffmpeg \
        mkvtoolnix=104.0-0~debian12bunkus01 \
        gosu \
        tzdata \
 && apt-get purge -y --auto-remove curl gnupg \
 && rm -rf /var/lib/apt/lists/* \
 && mkvmerge --version \
 && LC_ALL=C.UTF-8 locale charmap | grep -qx UTF-8

# Fixed baseline ids; the entrypoint remaps them to PUID/PGID at start.
RUN groupadd -g 1000 dubarr \
 && useradd -u 1000 -g 1000 -M -d /app -s /usr/sbin/nologin dubarr

COPY --from=backend /dubarr /app/dubarr
COPY docker/entrypoint.sh /app/entrypoint.sh
RUN chmod 0755 /app/entrypoint.sh /app/dubarr \
 && mkdir -p /config \
 && chown dubarr:dubarr /config \
 && chmod 0700 /config

# The binary lives in /app; put it on PATH so `dubarr` resolves in a shell
# inside the container.
ENV PATH="/app:${PATH}"

WORKDIR /app
VOLUME ["/config"]
EXPOSE 8080

# No DUBARR_* / DATA_DIR application env: the entrypoint passes --data-dir.
ENTRYPOINT ["/app/entrypoint.sh"]
