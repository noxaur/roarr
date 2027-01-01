# Configure roarr

[Quick start](README.md#quick-start) · [Existing apps](#existing-apps) · [Storage](#storage) · [Video conversion](#video-conversion) · [Updates](#image-updates) · [Settings](#settings)

## Existing apps

Already have Jellyfin, Seerr, Prowlarr and qBittorrent? Copy just the
`roarr` service from [the native stack](docker-compose.native.yml) into your
Compose file. Join the same Docker network, adjust the URLs and mounts,
and sign in with a Jellyfin admin. Enter credentials in **Admin → Connections**.

Use service names and internal ports between containers. For apps outside
Docker, use a reachable LAN address. If a `localhost` URL fails inside the
container, roarr also tries the Docker host.

### Sonarr and Radarr

Use [the Arr example](docker-compose.yml) to keep your current download
clients, profiles and import rules. Replace `change-me` or remove the
variable and enter the value in Admin. Remove unused connections. Keep
sign-in enabled before making roarr reachable outside your machine.

The default import mode is `arr`. The Quick start explicitly sets `native`
and `IMPORT_STANDALONE=true`, so roarr manages both libraries and fetches
approved Seerr requests. Native downloads use torrents. Keep Arr for Usenet.

To switch an existing library, back up `/config` and open **Admin → Import → Take over**. Review the checks before starting. roarr imports the library
records and monitoring choices, leaves media in place and stops using
Sonarr and Radarr. See [takeover limits](docs/native-import.md#limitations).

## Storage

Keep downloads and media on the same filesystem. Mount their common parent
once in roarr so a seeding download and its library entry can share the same
disk space. The native example gives qBittorrent access only to downloads
and Jellyfin read-only access to the library.

If qBittorrent sees `/downloads` where roarr sees `/data/downloads`, set
these on roarr. Map the incomplete folder too if you use a separate one.

```yaml
QBIT_SAVE_PATH: /downloads
QBIT_PATH_MAP: /downloads=/data/downloads
```

For automatic cleanup, set a share limit that meets your tracker's rules
and choose **Stop torrent** in qBittorrent. After a successful import,
roarr removes its completed downloads once seeding stops. Unlimited seeds
keep their data.

The Quick start stores settings and credentials under `config/`. Back up
that directory. Set `PUID` and `PGID` in `.env` to the numeric owner of
your media. The example defaults to `1000:1000`. The image alone runs as
UID 65532. When changing users, make sure the new user can write to
`/config` and the media folders.

## Video conversion

Conversion is **off by default**. Enabling it in **Admin → Conversion** lets
roarr replace new imports with smaller files. It leaves your existing library
alone. Conversion is lossy. Back up irreplaceable originals, allow space for
a temporary file beside each video and check that your players can play
every format in the mode you choose.

### Intel GPU

On Linux amd64, save [Dockerfile](Dockerfile), [.dockerignore](.dockerignore)
and [docker-compose.vaapi.yml](docker-compose.vaapi.yml) beside your Compose file.
The overlay uses BuildKit to combine your chosen release with the Intel
driver. Only roarr gets the render device.

Run `stat -c %g /dev/dri/renderD128` and set `ROARR_RENDER_GID` to that
number in `.env`. If your Intel device has a different path, use it in
the command and set `ROARR_RENDER_DEVICE` to that path too.

Keep the overlay active across updates by adding one line to `.env`.

| Setup | Line to add |
|---|---|
| Quick start | `COMPOSE_FILE=compose.yaml:docker-compose.vaapi.yml` |
| Arr example | `COMPOSE_FILE=docker-compose.yml:docker-compose.vaapi.yml` |

Build or update just roarr with `docker compose up -d --build --no-deps roarr`.

Choose **Hardware · HEVC or H.264** in **Admin → Conversion** before enabling
it. Check the selected encoder there when the schedule opens. If the trial
fails, check device permissions and the logs, then toggle conversion off
and back on to retry.

### Choosing an encoder

| Mode | Tries in order |
|---|---|
| `software` (default) | 10-bit AV1 on the CPU using SVT-AV1 or libaom |
| `auto` | NVIDIA 10-bit AV1, Intel HEVC Main, Intel low-power H.264 High |
| `hevc` | Intel HEVC Main, then H.264 High |
| `h264` | Intel low-power H.264 High |

Hardware modes run one job at a time and never fall back to software.
They consider high-rate MKVs of at least 15 minutes with a single
progressive 8-bit SDR H.264 video. Samples must predict **35%** savings
and the whole file must save **25%**. A higher minimum applies to both.
Software AV1 supports MKV, MP4 and M4V and skips AV1 and Dolby Vision.

Hardware conversion requires a single link. For native torrent imports,
**Waiting for the download hardlink to be removed** means roarr will check
again automatically. Arr imports and older releases skip shared files,
so schedule conversion after seeding. Software can replace the library
copy while the seed keeps the original, so reported savings can exceed
space freed.

With a Jellyfin API key, hardware jobs wait during playback or when sessions
are unavailable. **Pause** survives restarts. **Schedule** uses the container's
time zone. Set `TZ` in `.env` for local time. A window can run past midnight.

For NVIDIA, build from a checkout with
`docker build --build-arg FFMPEG=hardware -t roarr:hardware .`. Use the
NVIDIA Container Toolkit, `--gpus all` and
`-e NVIDIA_DRIVER_CAPABILITIES=compute,video,utility`. You need AVC decode
and 10-bit AV1 encode from 8-bit input.

## Image updates

The examples default to `stable`. The `latest` tag receives the same manual
releases. Back up `/config` before changing channels. Set `ROARR_IMAGE` in
`.env` to choose a different build.

| Channel | Image |
|---|---|
| Stable | `ghcr.io/noxaur/roarr:stable` |
| Tested builds of main | `ghcr.io/noxaur/roarr:nightly` |
| Specific build | `ghcr.io/noxaur/roarr@sha256:<index digest>` |

Update just roarr with `docker compose up -d --no-deps --pull always roarr`.
To roll back, choose the previous image and repeat. For Intel, use the
[overlay command](#intel-gpu) instead.

## Settings

Start in **Admin**. Set audio languages, subtitles and quality under
**Release rules**. For a single show or movie, change languages next to **Get**.

Environment variables lock the corresponding fields in Admin. Remove an
override and recreate roarr to use the saved value again. Defaults below
apply to the image. The [native Compose file](docker-compose.native.yml)
supplies its own URLs, paths, authentication and import mode.

### Connections

| Service | Variables | Used for |
|---|---|---|
| Prowlarr | `PROWLARR_URL`, `PROWLARR_API_KEY` | Required for indexer searches. |
| Seerr | `SEERR_URL`, `SEERR_API_KEY` | Standalone metadata, search and requests. Jellyseerr and Overseerr also work. |
| Jellyfin | `JELLYFIN_URL`, `JELLYFIN_API_KEY` | Sign-in, library refresh and playback checks. |
| qBittorrent | `QBIT_URL`, `QBIT_USERNAME`, `QBIT_PASSWORD` | Native downloads and watch-first packs. Sonarr can supply the URL and username. |
| Sonarr | `SONARR_URL`, `SONARR_API_KEY` | Shows. Discovered through Prowlarr if omitted. |
| Radarr | `RADARR_URL`, `RADARR_API_KEY` | Movies. Discovered through Prowlarr if omitted. |

### Sign-in and server

| Variable | Default | Purpose |
|---|---|---|
| `AUTH_MODE` | Automatic | Chooses `password` for a shared password, then `jellyfin` for a Jellyfin URL. Otherwise `none` allows access without sign-in. |
| `AUTH_PASSWORD` | — | Shared password for `password` mode. |
| `JELLYFIN_ADMIN_ONLY` | `true` | Limit sign-in to Jellyfin admins. |
| `TRUSTED_PROXIES` | — | Comma-separated proxy IPs or CIDRs trusted to forward client IPs for sign-in throttling. |
| `PORT` | `3847` | HTTP port inside the container. |
| `ROARR_DATA` | `/config` | Writable folder for settings, library records and queues. |
| `LOG_LEVEL` | `info` | Set to `debug` for more detail. |
| `ROARR_IN_DOCKER` | Automatic | Force container detection on or off with `true` or `false`. |
| `DOCKER_HOST_ADDR` | Automatic | Host address to try if a connection to `localhost` fails inside the container. |

### Search and downloads

| Variable | Default | Purpose |
|---|---|---|
| `WATCH_FIRST` | `true` | Download packs in episode order and import each episode as it finishes. |
| `PREFETCH` | `true` | Search as soon as you open a show. |
| `INDEXER_TIMEOUT` | `30` | Seconds to wait for each indexer. |
| `CACHE_MINUTES` | `20` | Minutes to reuse search results. |
| `SEERR_AUTO_FETCH` | `false` | Get approved Seerr requests. Always on in standalone mode. To avoid duplicate grabs with Arr, enable **Prevent Search** in Seerr. |

### Imports

| Variable | Default | Purpose |
|---|---|---|
| `IMPORT_MODE` | `arr` | Use Sonarr and Radarr or choose `native` for direct qBittorrent imports. |
| `IMPORT_STANDALONE` | `false` | Let roarr manage both libraries in native mode, even if Prowlarr knows about Arr. |
| `TV_ROOT`, `MOVIES_ROOT` | — | Library folders as roarr sees them. |
| `IMPORT_TRANSFER` | `hardlink` | Hardlink when possible, otherwise copy. Choose `copy` to always copy or `move` to give up seeding. |
| `QBIT_PATH_MAP` | — | Comma-separated `qbit-path=roarr-path` pairs. See [Storage](#storage). |
| `QBIT_CATEGORY` | `roarr` | Category for native downloads. |
| `QBIT_SAVE_PATH` | Client default | Save folder as qBittorrent sees it. |
| `MISSING_SEARCH_HOURS` | `24` | Hours between searches for missing monitored titles. `0` disables this pass. New episodes are still checked as they air. |
| `RSS_SYNC_MINUTES` | `15` | Minutes between checks for new releases and upgrades. `0` disables feed checks. |

### Verification and conversion

| Variable | Default | Purpose |
|---|---|---|
| `VERIFY_MEDIA` | `auto` | Check downloads when ffprobe is installed. With `true` or an explicit probe path, native imports wait for the probe. Use `false` to disable checks. |
| `FFMPEG_PATH`, `FFPROBE_PATH` | System path | Override the tools used by verification and conversion. |
| `VERIFY_PATH_MAP` | — | Map download paths, for example `/downloads=/data/downloads`. |
| `TRANSCODE` | `false` | Enable lossy conversion of new imports. |
| `TRANSCODE_MODE` | `software` | [Choose an encoder](#choosing-an-encoder). |
| `TRANSCODE_MIN_SAVINGS` | `15` | Minimum percentage saved. Hardware requires at least 25%. |
| `TRANSCODE_PATH_MAP` | — | Map Arr media paths, for example `/tv=/data/media/tv`. |
| `TRANSCODE_NICE` | `10` | CPU niceness from 0 to 19. Higher gives other processes priority. |
| `TRANSCODE_CONCURRENCY` | `1` | Software jobs at once, from 1 to 8. |
| `TRANSCODE_CRF` | `0` | Software quality from 1 to 63. Lower is better. Zero picks a value from 26 for SD to 34 for 4K. |
| `TRANSCODE_PRESET` | `8` | SVT-AV1 speed from 1 to 13. Higher is faster. Zero restores the default. |
| `TRANSCODE_FILM_GRAIN` | `0` | Software grain synthesis from 1 to 50. Zero disables it. |
