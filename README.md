<p align="center"><img src="frontend/public/icon-512.png" alt="Dubarr" width="128"></p>

# Dubarr

Self-hosted audio vault and dub muxer for a Radarr/Sonarr library.

## What Dubarr is

Dubarr owns one library, the Audio Vault. It keeps a read-only mirror of your Radarr/Sonarr library, extracts donor audio into the vault losslessly, measures the offset against the target's own track, and muxes that audio into the target. Metadata comes from the media manager, so a working Radarr and/or Sonarr is a prerequisite.

## What it does

- Mirrors what Radarr/Sonarr report, so the titles you already have are the ones you see.
- Archives the chosen audio track from a donor release.
- Measures the offset across the whole film, and shows where the dub drifts or was cut.
- Muxes into the target without re-encoding the video, validates the result with `ffprobe`, then publishes it by atomic rename.
- Organises the vault with arr-style templates; a preview lists every move before anything is applied.
- Curates the vault: remove a track to Trash, or replace it with better audio.

The vault is write-once against the pipeline. A job copies out to a temp folder and verifies SHA-256; only archiving and explicit operator actions write to the vault, and removed or replaced tracks go through Trash.

## Before you start

- A working Radarr and/or Sonarr. Dubarr has no metadata source of its own.
- `ffmpeg`, `ffprobe` and `mkvmerge` on `PATH`.
- Linux. Native and Docker are supported; there is no Windows build.

## Docker

The compose file below runs the published image, with `/config` for state and `/media` for your library.

```yaml
services:
  dubarr:
    image: subject928/dubarr:latest
    container_name: dubarr
    restart: unless-stopped
    ports:
      - "8080:8080"
    environment:
      PUID: "1000"
      PGID: "1000"
    volumes:
      - ./config:/config
      - /srv/media:/media
```

Then start it:

```sh
docker compose up -d
```

Open <http://localhost:8080> and finish the wizard.

`/media` must be writable: a replace mux writes the finished file beside the target, so mount it read-write and give it to `PUID`/`PGID` first:

```sh
sudo mkdir -p /srv/media && sudo chown -R 1000:1000 /srv/media
```

Every Compose variable is documented in [docker/README.md](docker/README.md).

`/config` holds the database and the keyfile. Back it up, because losing it loses your encrypted secrets. Startup problems show in `docker compose logs -f dubarr`.

### Behind a reverse proxy

Every request that arrives through a TLS-terminating proxy (SWAG, Traefik, Caddy, nginx) reaches Dubarr from the proxy's address, so login throttling would treat all clients as one. Add the proxy's source network under **Settings → Security options → Trusted proxies** — for example the proxy container's `/32` on a Docker bridge, or `192.168.0.0/24` when the proxy is another host.

Only a connection from a listed network may set the client address from `X-Forwarded-For`; the rightmost hop that is not itself a trusted proxy is used, and the header is ignored entirely otherwise. List every proxy in the chain that appends a hop — the walk skips only hops that are themselves listed, so an unlisted proxy becomes the client and every caller behind it shares one bucket. If you cannot list them all, have the nearest proxy overwrite `X-Forwarded-For` with the address it received the connection from, and strip any inbound header from clients; callers behind an earlier proxy then share one bucket.

Leave the list empty when Dubarr is reached directly: forwarded headers are then never trusted. Never list client networks, and never use `0.0.0.0/0` or `::/0` — either makes the header spoofable and the throttle pointless. The change applies on the next login; no restart.

## Linux binary

Download the archive for your architecture from [the releases page](https://github.com/Subject412/dubarr/releases), verify it, then install:

```sh
sha256sum -c --ignore-missing dubarr_<version>_checksums.txt
tar -xzf dubarr_<version>_linux_amd64.tar.gz
sudo install -m 0755 dubarr_<version>_linux_amd64/dubarr /usr/local/bin/
sudo install -d -m 0700 -o "$USER" -g "$(id -gn)" /var/lib/dubarr
dubarr --data-dir /var/lib/dubarr --listen 127.0.0.1:8080
```

Use `dubarr_<version>_linux_arm64.tar.gz` on arm64. Each archive also contains `README.txt` and `LICENSE`. The binary contains everything Dubarr itself needs, but not `ffmpeg`, `ffprobe` or `mkvmerge`.

Check `GET /api/health` after start; it reports whether the three external tools were found.

No service unit is installed with the archive; run the binary under your own supervisor or as a systemd unit.

Dubarr is pre-1.0: pin an exact tag for production (Docker: set `image: subject928/dubarr:<version>`) and read the release notes before upgrading.

## First run

The wizard creates the admin account. It then asks for the watch folder, the vault, a temp folder, your media roots, and the Radarr/Sonarr connections. In Docker, enter paths as the container sees them (`/media/...`). The temp folder may not be the vault or inside it.

Settings and secrets live in the data directory, never in environment variables. Radarr/Sonarr URLs and API keys are encrypted there.

## Documentation

- [VISION.md](VISION.md) — what Dubarr is, what it is not, and the rules that hold.
- [GLOSSARY.md](GLOSSARY.md) — the domain vocabulary: donor, target, vault, gate, and so on.
- [docs/adr/](docs/adr/) — architecture decision records.
- [docs/RELEASING.md](docs/RELEASING.md) — versioning, release process and archive layout.
- [docker/README.md](docker/README.md) — container packaging, storage layout and Compose variables.
- [CHANGELOG.md](CHANGELOG.md) — what changed in each release, with upgrade notes.

## License

MIT — see [LICENSE](LICENSE).
