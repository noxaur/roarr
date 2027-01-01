# roarr

One fast, quiet UI on top of **Sonarr, Radarr, Prowlarr, Seerr and Jellyfin**.

Search anything that exists, see what your indexers have **within half a
second**, and get exactly as much as you want: one episode, a season, a whole
show, a movie or a whole collection. Let roarr pick the best release, or pick
it yourself. Season packs download episode by episode, and each episode lands
in Jellyfin as soon as it is done.

One Docker image, one port, one volume.

## Quick start

```yaml
# docker-compose.yml
services:
  roarr:
    image: ghcr.io/noxaur/roarr:stable
    restart: unless-stopped
    ports: ["3847:3847"]
    volumes: [roarr-config:/config]
    extra_hosts: ["host.docker.internal:host-gateway"]
    environment:
      PROWLARR_URL: http://prowlarr:9696
      PROWLARR_API_KEY: ...
      SONARR_URL: http://sonarr:8989        # optional: discovered from Prowlarr
      SONARR_API_KEY: ...
      RADARR_URL: http://radarr:7878        # optional: discovered from Prowlarr
      RADARR_API_KEY: ...
      SEERR_URL: http://seerr:5055          # optional
      SEERR_API_KEY: ...
      JELLYFIN_URL: http://jellyfin:8096    # optional
      JELLYFIN_API_KEY: ...
      QBIT_URL: http://qbittorrent:8080     # optional (watch-first)
      QBIT_PASSWORD: ...
volumes:
  roarr-config:
```

```sh
docker compose up -d                          # run
docker compose pull && docker compose up -d   # update
```

Open `http://<host>:3847`. Put roarr on the same Docker network as the rest
of the stack so container names resolve. Apps that are only published on the
host's ports work too: a `localhost` / `127.0.0.1` URL (yours, or one roarr
discovers in Prowlarr or Sonarr) is retried on the Docker host
(`host.docker.internal`, then the default gateway) when nothing answers inside
the container. Release links handed to Sonarr/Radarr are rewritten to the
Prowlarr address *they* use, so the apps do not need to resolve the same names
as roarr. Settings, connections included, can also be changed under
**Admin** (account menu) and are saved in `/config`. A setting given as an
environment variable is locked there. Saving other settings preserves the
value underneath each override. Remove the variable and restart to use the
saved value again.

### Image updates

`stable` is the default. Existing installs on `latest` get the same manual
releases. To try each tested build of `main`, change just the roarr image
to `ghcr.io/noxaur/roarr:nightly`. To switch back, use `:stable`. To pin a
specific build, use `ghcr.io/noxaur/roarr@sha256:<index digest>`.

Back up `/config` before trying a nightly. Apply either change with
`docker compose up -d --no-deps --pull always roarr`. Repeat to update,
or point your container updater at that service.

### Configuration

| Variable | Default | |
|---|---|---|
| `PROWLARR_URL`, `PROWLARR_API_KEY` | — | **Required.** All searching goes through Prowlarr's indexers. |
| `SONARR_URL`, `SONARR_API_KEY` | from Prowlarr | Shows. Read from Prowlarr's *Apps* if unset. |
| `RADARR_URL`, `RADARR_API_KEY` | from Prowlarr | Movies. Same. |
| `SEERR_URL`, `SEERR_API_KEY` | — | Fast TMDB search with posters, request inbox. Works with Seerr, Jellyseerr and Overseerr. |
| `JELLYFIN_URL`, `JELLYFIN_API_KEY` | — | Sign in with Jellyfin accounts; refresh the library right after each import. |
| `QBIT_URL`, `QBIT_USERNAME`, `QBIT_PASSWORD` | host/user from Sonarr | Watch-first packs and "download anyway". Sonarr hides the password, so set `QBIT_PASSWORD`. |
| `AUTH_MODE` | `password` with a shared password, then `jellyfin` with a Jellyfin URL, otherwise `none` | `jellyfin` requires a Jellyfin URL. `password` requires a shared password (`AUTH_PASSWORD`). `none` disables sign-in. |
| `JELLYFIN_ADMIN_ONLY` | `true` | Only Jellyfin admins may sign in. |
| `TRUSTED_PROXIES` | — | Reverse proxies (IPs or CIDRs, comma separated) whose `X-Forwarded-For` roarr believes when it throttles failed sign-ins. Without it, every client behind the proxy shares one limit. |
| `WATCH_FIRST` | `true` | Download packs in episode order and import as each finishes. |
| `PREFETCH` | `true` | Start searching a show as soon as its page opens. |
| `SEERR_AUTO_FETCH` | `false` | Grab newly approved Seerr requests automatically. Turn on Seerr's "prevent search" for its Sonarr/Radarr servers so they don't search too. Always on after a standalone takeover. |
| `IMPORT_MODE` | `arr` | `arr`: Sonarr/Radarr download and import. `native`: roarr sends torrents to qBittorrent and imports them itself. See [Native import](#native-import). |
| `TV_ROOT`, `MOVIES_ROOT` | — | Native mode: library folders, as roarr sees them. |
| `IMPORT_TRANSFER` | `hardlink` | Native mode: `hardlink` (copies when a link is impossible), `copy` or `move`. |
| `QBIT_PATH_MAP` | — | Native mode: `qbit-path=roarr-path` pairs, comma separated, when the containers mount downloads at different paths. |
| `QBIT_CATEGORY` | `roarr` | Native mode: qBittorrent category for roarr's torrents. |
| `QBIT_SAVE_PATH` | qBittorrent default | Native mode: save path for roarr's torrents. |
| `MISSING_SEARCH_HOURS` | `24` | Native library: every N hours, search for monitored episodes and movies that aired but are not on disk, and get the best releases. `0` turns it off. New episodes are searched as they air either way. |
| `RSS_SYNC_MINUTES` | `15` | Native library: every N minutes, read each indexer's feed of new releases and get those a monitored episode or movie is missing (or, at the quality cutoff, would upgrade). `0` turns it off. |
| `IMPORT_STANDALONE` | `false` | Native mode: roarr runs the library and does not use Sonarr or Radarr, even when they are configured. **Take over** under Admin → Import sets it. |
| `INDEXER_TIMEOUT` | `30` | Seconds before giving up on a slow indexer. |
| `CACHE_MINUTES` | `20` | How long indexer answers are reused. |
| `PORT` | `3847` | |
| `VERIFY_MEDIA` | `auto` | Check finished downloads with ffprobe/ffmpeg. `auto` is on when `ffprobe` is installed. `FFPROBE_PATH` and `FFMPEG_PATH` override the lookup for checks and conversion. With `VERIFY_MEDIA=true` or an explicit probe path, native imports wait for an unavailable probe to return. `false` turns checks off. |
| `VERIFY_PATH_MAP` | — | `client=roarr` path prefixes, comma-separated, when roarr sees qBittorrent's files under another path (`/downloads=/data/downloads`). |

### Video conversion (optional, off by default)

**Admin → Conversion** can replace new Sonarr, Radarr and native imports with
smaller files. It does not scan the existing library. Conversion is lossy.
Keep a separate backup of anything irreplaceable, especially film grain or
fine texture. The temporary recovery copy is deleted after a successful swap.

Choose a mode whose **every output format** plays on your usual devices.
Check Jellyfin with your normal container, audio and subtitle selections.
A client that needs video transcoding or subtitle burn-in can cost more CPU
on every viewing.

| `TRANSCODE_MODE` | Encoder preference, first working choice wins |
|---|---|
| `software` (default) | 10-bit AV1 using SVT-AV1, or libaom if SVT is absent. Existing settings and the standard image use this mode. |
| `auto` | 10-bit AV1 with NVIDIA NVDEC/NVENC, then 8-bit HEVC Main with VA-API, then low-power H.264 High with VA-API. |
| `hevc` | VA-API HEVC Main, then VA-API H.264 High. |
| `h264` | Low-power VA-API H.264 High only. |

Hardware modes never fall back to software. They consider high-rate MKVs
of at least 15 minutes with one progressive 8-bit 4:2:0 SDR H.264 video.
HDR, higher bit depths, covers, attachments, data tracks and shared files
(including active seed hardlinks) are skipped. Three four-second samples
must predict **35%** savings. The actual file including copied streams must
save **25%**. A higher user minimum applies to both checks. A failed check
keeps the original. Software AV1 retains its own minimum and supports MKV,
MP4 and M4V. It skips AV1 and Dolby Vision.

| Variable | Default | |
|---|---|---|
| `TRANSCODE` | `false` | Turn the converter on. |
| `TRANSCODE_CONCURRENCY` | `1` | Software conversions at once (1–8). Hardware always runs one at a time. |
| `TRANSCODE_NICE` | `10` | CPU niceness of ffmpeg (0-19). |
| `TRANSCODE_CRF` | auto | Software quality (lower is better, 0-63). Auto: 26 for SD, 28 for 720p, 30 for 1080p, 32 for 1440p, 34 for 4K. |
| `TRANSCODE_PRESET` | `8` | Software SVT-AV1 speed from 1 to 13. Zero uses the default. Higher is faster, with a little less quality per byte. 8 is about 1.5x faster than 6 for about 0.3 less VMAF at the same size; use 6 on a fast CPU, 10 only on a very slow one. |
| `TRANSCODE_FILM_GRAIN` | `0` | Software film-grain synthesis level (0 = off, 1-50). Try 8-12 for grainy film sources. |
| `TRANSCODE_MIN_SAVINGS` | `15` | Keep the original unless the result is at least this many percent smaller. |
| `TRANSCODE_PATH_MAP` | — | Only if roarr sees the media under other paths than Sonarr/Radarr: `/tv=/media/tv,/movies=/media/movies`. |

#### Hardware runtime

The default image includes static FFmpeg and ffprobe. Build with
`--build-arg FFMPEG=false` to omit both. Hardware needs a different
FFmpeg build plus device access. The optional Linux amd64 image includes
FFmpeg, shared libraries and the full Intel iHD driver from Debian non-free.
Building the image leaves conversion off unless you already enabled it.

For Intel, start from a source checkout. Set up the service and media mounts
in `docker-compose.yml`, then map the host's Intel render node and its numeric
group to the nonroot container.

```sh
export ROARR_RENDER_DEVICE=/dev/dri/renderD128
export ROARR_RENDER_GID=$(stat -c %g "$ROARR_RENDER_DEVICE")
docker compose -f docker-compose.yml -f docker-compose.vaapi.yml up -d --build
```

For NVIDIA, build with `docker build --build-arg FFMPEG=hardware -t roarr:hardware .`.
Use that image with a compatible NVIDIA driver, NVIDIA Container Toolkit,
`--gpus all` and `-e NVIDIA_DRIVER_CAPABILITIES=compute,video,utility`.
The GPU must support AVC decode and 10-bit AV1 encode from 8-bit input.
Outside Docker, supply FFmpeg with libx264, the chosen hardware codecs and
their runtime libraries. VA-API uses `/dev/dri/renderD128`.

Enable conversion with the desired mode in Admin. While the schedule is
open, roarr runs an encode and decode trial. If unavailable, check the
reported error and server logs. Toggle conversion off and back on after
fixing device access to repeat the trial. Admin and `GET /api/transcode`
show the selected encoder, queue, skip reasons and logical file size saved.
Snapshots and other copies can keep blocks allocated.

#### Playback and scheduling

- With a Jellyfin URL and API key, hardware jobs wait during playback,
  including pauses, or when roarr cannot check sessions. Checks run about
  every 15 seconds while work is pending. Use off-hours windows for other
  players and shared GPUs. CPU niceness cannot reserve a video engine.
- **Pause** holds the queue. A file that is being converted is suspended where
  it is and continues on **Resume**. Samples and jobs on platforms without
  process suspension restart from the queue. Pause survives a restart.
- **Schedule** limits conversion to weekly windows, for example Mon-Fri
  22:00-07:00 and all of Saturday and Sunday. A window that ends at or before
  its start time runs past midnight. Outside the windows, running files are
  suspended the same way. Times are the server's local time: set `TZ` on the
  container (for example `TZ: Europe/Oslo`). No windows means any time.
- `POST /api/transcode/pause` and `POST /api/transcode/resume` do the same as
  the buttons.

roarr needs **read/write access to your media folders, at the same paths
Sonarr/Radarr use** (mount them into the roarr container like you do for
Sonarr; with `user:` set to a uid that may write to them). Without these
mounts every job fails with "cannot read file". If you add `user:` to an
existing install, give the config volume to that uid once:
`docker run --rm -v <project>_roarr-config:/c alpine chown -R 1000:1000 /c`.

Allow space for the temporary output next to the input. roarr verifies
the output before replacing the original at the same path, then asks
Sonarr/Radarr to rescan and Jellyfin to refresh. Hardware skips hardlinks
at processing time. Software can replace the library copy while the torrent
retains the original data.

Bind-mounting a host folder on `/config` instead of a named volume? The image
runs as uid 65532. Add `user: "1000:1000"` (your uid) to the service.

## What it does

**Search anything.** Press <kbd>⌘K</kbd> (or <kbd>/</kbd>) on any page.
Typing filters your library instantly; the whole library is sent to the
browser once, so it needs no requests. Everything else comes from TMDB
through Seerr in about 250 ms, or from Sonarr/Radarr lookups. Titles that are
not in Sonarr/Radarr yet can be browsed and searched, and are added
(unmonitored, no automatic search) the moment you grab something. Movies can
be fetched straight from the search list with <kbd>⌘↵</kbd>.

If Seerr takes longer than 350 ms and both Sonarr and Radarr are connected,
roarr also asks them. Their results can appear first if both lookups succeed
and at least one finds a title. If one lookup fails, roarr waits for Seerr
and keeps any matches if Seerr also fails or times out. These fallback
results interleave shows and movies without Seerr's ranking, ratings or
request status.

**See what indexers have, fast.** roarr talks to Prowlarr one indexer at a
time *in parallel* and streams each answer to the page as it arrives. A slow
or dead indexer never blocks the others. Every release is parsed and scored
on arrival. It is labelled as an episode, multi-episode, season pack,
multi-season pack or complete series, and mapped to the exact episodes it
contains.

**One question, one button.** A show page asks *what do you want?*:
missing episodes, a season, the whole show, or the episodes you tick. A movie
page asks the same about its collection. Missing is picked for you, and the
show is already being searched, so the usual case is a single press of
**Get**.

**roarr picks, or you do.** *Best pick* always shows what **Get** will grab:
the cheapest set of releases covering your selection. It prefers one season
pack over ten equal singles, and better singles over a worse pack. Once every
indexer has answered, **Get** grabs exactly that plan. Before then, roarr
waits until the plan is stable, without waiting for the slowest indexer once
every wanted episode is covered. **Choose release myself** opens the full
list, re-ranked for your selection so a 60-episode pack drops below the
single episode you asked for.

If a link fails or a client refuses a release, roarr automatically tries
the next best match for just the missing items, up to four attempts per item.
A manual pick goes first. Its alternatives follow your usual preferences.
A lost response after submission stops retries because the download may
already be running. Failed attempts are skipped for this request only.

**Watch-first packs.** When a pack goes to qBittorrent, roarr:
1. Downloads its files in episode order: a rolling priority window plus
   sequential pieces.
2. Skips files outside your selection and keeps requested replacements.
3. Imports each finished episode into Sonarr right away, by copy/hardlink so
   the torrent keeps seeding.
4. Has Jellyfin refresh that show.

Episode 1 is watchable long before the pack is done. Sonarr's own import at
the end recognises the episodes that are already imported.

**Manage what you already have.** Every episode shows the file on disk
(quality, codec, size, release group) and a bookmark for monitoring. The
`⋯` menu on an episode or season can:
- **Replace** it: delete the current file and get roarr's best pick, or a
  release you choose.
- **Delete** the file, optionally unmonitoring it so Sonarr leaves it alone.
- Hand the search to Sonarr instead.

Tick episodes (shift-click ticks a run, <kbd>Esc</kbd> clears) and a bar
offers the same for all of them at once. **Manage** on a show or movie
toggles monitoring, moves it to another quality profile, rescans the disk,
or removes it from Sonarr/Radarr with or without its files. Movies get the
same replace and delete controls. Everything destructive asks first.

**Grabbing stays with the \*arrs** (default `IMPORT_MODE=arr`). Releases are pushed to Sonarr/Radarr
(`/release/push`), so their download clients, categories, history, blocklist
and import pipeline all apply. If the *arr declines a release you explicitly
chose, roarr shows the reason and offers **Download anyway**. That sends it
to qBittorrent using the category configured in Sonarr or Radarr. If the
app has no enabled qBittorrent client, you may need to import the download
manually. Watch-first packs are still imported by roarr.

**Requests.** Use **Approve and get** to approve a Seerr request and fetch
it in one go. With `SEERR_AUTO_FETCH` on, roarr checks approved requests
updated in the last seven days. You can approve or decline separate 4K
editions in the inbox. Their downloads stay with the service configured
in Seerr.

**Fakes are caught.** Each download is checked once its files are on disk;
a pack is checked as soon as its first episode is complete. roarr:
1. Rejects payloads with executables, only archives, or only a sample or
   trailer, and lengths far from the episode or movie runtime.
2. Samples 7 frames across the file and fails black, flat or one static
   slate.
3. Compares the release name with the streams: resolution, codec, HDR,
   10-bit, audio languages (MULTi, GERMAN DL, VFF) and subtitles (ENG SUBS,
   VOSTFR), including subtitle tracks that are empty.
4. Fails a file whose audio is all in languages you did not pick, or that
   lacks full subtitles in a language you need. The defaults are under
   Admin → Release rules (English audio, no subtitles needed out of the
   box); a show or movie can pick its own next to **Get**.

A failed download is blocklisted, deleted with anything it imported, and
replaced with the next best release at once. `GET /api/verify` lists
verdicts; `POST /api/verify/{hash}/regrab` does the same for a download you
want gone. Needs ffmpeg in the container and the
download folder mounted.

## Native import

By default Sonarr and Radarr download and import everything roarr grabs.
With `IMPORT_MODE=native` roarr does it itself:

1. **Get** sends the torrent straight to qBittorrent (category `roarr`).
2. roarr maps every file in the torrent to an episode (or picks the main
   movie file). Samples, extras (featurettes, trailers, behind the scenes)
   and episodes already in the library are not downloaded.
3. Each finished file is hardlinked (copied if that is impossible) into a
   Jellyfin-style library, while the torrent keeps seeding:

   ```
   TV_ROOT/Show Name (2019)/Season 01/Show Name - S01E02.mkv
   TV_ROOT/Show Name (2019)/Season 01/Show Name - S01E03-E04.mkv
   TV_ROOT/Show Name (2019)/Season 01/Show Name - S01E02.en.forced.srt
   MOVIES_ROOT/Movie Name (2010)/Movie Name (2010).mkv
   ```

4. Jellyfin refreshes the title. Sonarr/Radarr rescan it too, if they
   are still configured and know it.
5. Once the import succeeds and seeding stops, roarr removes the torrent
   and its download files automatically. Library files stay in place.

Packs still download watch-first, in episode order. A better release
replaces the old file and its subtitles. An equal or worse release is
skipped, unless you picked it for those episodes. roarr remembers what it
imported in `/config/library.json`. Its torrents are in `/config/native.json`.
`GET /api/imports` shows both.

If roarr cannot decode a state file such as `native.json`, `watch.json`,
`verify.json`, `blocklist.json` or `languages.json`, it renames the file to
`<name>.corrupt-<time>`, logs an error and starts with empty state for that
file. If it cannot read or move aside `languages.json`, per-title language
edits stay disabled until you fix the file or its permissions and restart
roarr. A broken `library.json` stays in place and roarr runs from memory
until you fix it.

Metadata comes from Sonarr/Radarr when they are configured, otherwise from
TMDB through Seerr. Native mode needs Prowlarr and qBittorrent. It also
needs Seerr, Sonarr/Radarr, or both, for metadata.

```yaml
services:
  roarr:
    # ...
    volumes:
      - roarr-config:/config
      - /srv/data:/data            # same host folder as qBittorrent's
    environment:
      IMPORT_MODE: native
      TV_ROOT: /data/media/tv
      MOVIES_ROOT: /data/media/movies
      QBIT_URL: http://qbittorrent:8080
      QBIT_PASSWORD: ...
      # qBittorrent mounts /srv/data/torrents as /downloads:
      QBIT_PATH_MAP: /downloads=/data/torrents
```

Hardlinks only work inside one filesystem *and* one Docker volume. Mount
one parent folder that holds both downloads and library (for example
`/data/torrents` and `/data/media`) in roarr. Otherwise roarr copies.
`IMPORT_TRANSFER=move` saves the space but stops the torrent from seeding.

Without Sonarr and Radarr, roarr also keeps the library itself. The
library list, the show and movie pages, **Delete** (episode, season, movie
or the whole title) and **Search** use `/config/library.json`. A delete
removes only files that roarr knows, and only inside `TV_ROOT` and
`MOVIES_ROOT`. On its own, roarr also:

- grabs new episodes of monitored shows after they air, and searches for
  everything monitored that is missing once a day (`MISSING_SEARCH_HOURS`);
- upgrades files below your first preferred resolution or from a source
  weaker than WEB-DL, once a week per title;
- replaces a download that is dead, stalls for an hour, fails verification
  or holds nothing usable: it blocklists the release, removes the torrent
  and grabs the next best one;
- grabs approved Seerr requests after a standalone takeover. For a new
  native setup without Sonarr or Radarr, turn on `SEERR_AUTO_FETCH`.

Releases packed in ZIP, RAR, 7-Zip, tar or single-file compressed archives
are unpacked before the import.

### Leaving Sonarr and Radarr

**Admin → Import → Take over** moves an existing library to roarr in one
pass. Each series and movie in Sonarr and Radarr, with its monitoring and
files, goes into `/config/library.json`. So do title folders on disk that
neither knows, which roarr identifies through Seerr. Nothing on disk moves:
folders keep their names, and new episodes go into the season folders that
are there. roarr then switches to native mode and stops using Sonarr and
Radarr, so you can turn them off. Before it starts, the page checks what
roarr needs: qBittorrent, Seerr, library folders that roarr can write and
that hold Sonarr's and Radarr's root folders, and a download folder that
roarr can see.

See [docs/native-import.md](docs/native-import.md) for how it works and
what it does not cover.

## Why it is fast (measured)

Measurements come from `lab/`: real Sonarr 4, Radarr 6, Prowlarr 2 and
qBittorrent 5 in Docker, with 7 fake Torznab indexers that have realistic
latency, including a slow one and one that hangs 35% of the time. Full
write-up in [docs/experiments.md](docs/experiments.md).

| Episode search, 7 indexers (median of 5) | first results | everything |
|---|---|---|
| Sonarr interactive search (what roarr used at first) | 6.97 s | 6.97 s |
| Prowlarr aggregated search | 6.49 s | 6.49 s (48 s when an indexer hangs) |
| **roarr** | **0.52 s** | streamed as indexers answer |
| **roarr**, after opening the show page (prefetched) | **0.01 s** | cached |

Main tricks:
- One request per indexer, streamed to the browser over SSE.
- A priority queue per indexer: Prowlarr serializes requests to an indexer
  2 s apart, so the query for what you clicked jumps ahead of background
  prefetch.
- Show-wide prefetch when a page opens.
- Shared in-flight requests and a 20-minute result cache.
- Failed indexers are remembered for 90 s instead of costing their full
  timeout on every search.

## Development

```sh
make lab        # real *arr stack + fake indexers on localhost (needs Docker)
make build      # web UI + binary -> bin/roarr
make test
make bench      # search strategy benchmark against the lab
make swarm      # watch-first download strategy experiment
```

The UI is React + Vite (`web/`), built into `internal/webui/dist` and embedded
in the Go binary. `cd web && ROARR_API=http://localhost:3847 npm run dev`
gives hot reload against a running roarr. Without one, `node mock/server.mjs`
(in `web/`) serves a fake API with a small library, a release list that
exercises the language and subtitle columns, and a queue with stuck items.

```
cmd/roarr          entry point
internal/release   title parser, scoring, coverage, planner
internal/search    per-indexer prioritised fan-out + cache
internal/app       library, titles, search sessions, grab, watch-first, activity
internal/server    HTTP API, SSE, auth, static UI
internal/transcode video conversion queue (ffmpeg, ffprobe, verify)
internal/importer  native import: naming, file matching, hardlink/copy, library.json, hooks
internal/{arr,seerr,jellyfin,qbit}  upstream clients
lab/               docker lab, mock indexers, benchmarks, experiments
```
