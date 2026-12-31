# lab

A disposable, fully local stack for developing and measuring roarr:
real Sonarr, Radarr, Prowlarr and qBittorrent (plus optional Jellyfin and Seerr)
wired to **fake indexers** (`mockindexer`). No real trackers are contacted.

```sh
sh lab/scripts/seed-config.sh                     # API keys, auth-free configs
docker compose -f lab/docker-compose.yml up -d --build
python3 lab/scripts/bootstrap.py                  # indexers, apps, clients, library
# optional: Jellyfin + Seerr
docker compose -f lab/docker-compose.yml --profile full up -d
python3 lab/scripts/bootstrap_full.py > /tmp/full.env   # prints their API keys
```

The lab publishes its ports on `127.0.0.1` only. Open roarr at
http://localhost:3847 on the Docker host.

| Service | URL | Credentials |
|---|---|---|
| Sonarr | :8989 | API key `…abcd01` |
| Radarr | :7878 | API key `…abcd02` |
| Prowlarr | :9696 | API key `…abcd03` |
| qBittorrent | :8080 | admin / adminadmin |
| Jellyfin | :8096 | admin / adminadmin |
| Seerr | :5055 | via Jellyfin login |

## mockindexer

Seven Torznab indexers with different behaviour, each on its own hostname,
because Prowlarr rate-limits per indexer. Sharing one host would serialize
them all and make every fan-out strategy look bad.

| name | median latency | quirks |
|---|---|---|
| swiftbay | 0.35 s | ID search |
| eztvish | 0.9 s | ID search |
| nyaaish | 0.7 s | anime fansub naming, text only |
| torrentgala | 1.2 s | text search only |
| flarecf | 2.8 s | 15% HTTP 503, 50 results max |
| slowtracker | 5.5 s | ID search |
| deadpool | 1.5 s | hangs 45 s on 35% of requests |

Releases are generated deterministically for a small catalogue of real
TVDB/TMDB ids: episodes in many qualities, season packs, multi-season and
complete packs, and movies. Cross-posts share their hash and size so roarr
can deduplicate them. Earlier runs varied sizes by indexer. Switching to
per-title sizes also changed the random draws for coverage and seed counts,
so compare strategies on the same fixture.

`/stats` counts search requests on arrival, with status 0 until completion.
Resetting the log during a slow request keeps that request out of the next
benchmark. `/speed/0` turns off all latency.

Real torrents listed in `state/torrents/index.json` (created by
`swarm/maketorrent.py`) are served by every indexer, for end-to-end download
and import tests.

## Experiments

- `make bench` (`go run ./lab/bench -n 5`): search strategies compared (first
  result, 90%, complete, upstream requests), each on the first episode of a
  different season. The `roarr` strategy reads roarr's own `/api/search`
  stream and prints two rows per episode: `roarr-cold`, then `roarr-warm` for
  the same search repeated at once. A cold row needs a roarr that has not
  searched that season in the last `CACHE_MINUTES`; the bench warns when it
  sees cached answers. Restart the `roarr` service before a second run. The
  lab roarr must run with `AUTH_MODE=none`, its default there.
  Between independent trials the bench waits two seconds for Prowlarr's
  per-host rate limit. This wait is outside the timer. First and 90% use
  only runs with results. A dash means no results arrived. Completion time,
  result counts and requests include every run. For an even sample count,
  medians average the middle pair.
- `make swarm`, with the lab running: download-order strategies for season
  packs on a local throttled swarm (3 seeders, `swarm/experiment.py`). The
  first run builds the pack with ffmpeg in Docker and its torrent with
  `swarm/maketorrent.py`, which needs `uv`. If either the torrent or its index
  is missing, Make rebuilds both and restarts the mock indexer. The experiment
  deletes its own pack under `/data/downloads/exp` between runs. It stops if
  the same torrent is already downloading elsewhere. In `/tmp/swarm-results.json`,
  stalled trials have `null` timings.

Run `python3 -B -m unittest discover -s lab` from the repository root to
check the setup and swarm scripts without starting containers.

Results: [../docs/experiments.md](../docs/experiments.md).

## Lighthouse

From the repository root, use Node 22.19 or newer and set `CHROME_PATH` to a
Chrome or Chromium executable. The runner also finds the Playwright headless
shell installed for Bombadil. No Docker stack or running roarr is needed.

```sh
make build
npm ci --prefix lab/lighthouse
out=$(mktemp -d)
node lab/lighthouse/run.mjs "$out/current"
```

To compare builds, save the first production bundle before rebuilding. Use
the same runner, Chrome and fixtures for both. Each output directory must
be new.

```sh
cp -R internal/webui/dist "$out/before"
# Make the change, then build the second version.
make build
cp -R internal/webui/dist "$out/after"
node lab/lighthouse/run.mjs "$out/comparison" "$out/before" "$out/after"
```

Open `report.md` in the output directory for score ranges, median metrics,
failed binary checks and links to every raw Lighthouse JSON. Three fresh
navigations per build and scenario run serially, reversing the build order
each round. Set `RUNS=1` for a smoke test. Keep the raw reports outside the
checkout. Run `node --test lab/lighthouse/report.test.mjs` to check aggregation.

The loopback server uses roarr's static handler for both builds and the
in-memory mock for HTTP and WebSocket APIs. The test covers desktop routes
and Admin fragments, representative mobile routes and a 2,000-title shelf
on both devices. A missing page, incorrect tab or incomplete fixture fails
the run. The mock has synthetic data and no external artwork. The numbers
measure UI startup under Lighthouse's simulated throttling, excluding real
upstream latency and production socket compression.

## qBittorrent storage

Run `sh lab/scripts/qbit-storage.sh` with Docker running. This standalone
test creates two qBittorrent containers on an internal network, publishes
no ports and uses 48 MiB tmpfs mounts. It fills the downloader, restores
space, waits for roarr's one-minute recovery loop, and checks hardlink
identity, allocated bytes, reimport and removal. The containers and their
volumes are removed on exit. Set `QBIT_IMAGE` to test a different LinuxServer
qBittorrent tag.
