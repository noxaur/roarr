# Contributing to roarr

Thank you for your help. This page tells you how to set up, check and submit a change. It also tells how to run the lab, measure search speed and ship an image.

## Set up

- Install Go 1.25 or later, Node 22 or later and Docker.
- Clone the repository and run `make build`. This installs the UI packages, builds the UI and writes the binary to `bin/roarr`.

## Build and run

- `make build` builds the UI into `internal/webui/dist` and embeds it in `bin/roarr`. The Go build needs that folder, so build the UI before you run `go build` by hand.
- Local builds reuse the installed UI packages and compiled assets while their inputs and outputs match. Run `make web` after removing `web/node_modules/.roarr-deps` for a clean install and rebuild.
- `bin/roarr` starts the server on port 3847. It reads the same environment variables as the Docker image. See the [settings reference](CONFIGURATION.md#settings).
- `cd web && ROARR_API=http://localhost:3847 npm run dev` gives hot reload against a running roarr.
- `cd web && node mock/server.mjs` serves a fake API without a roarr or an upstream. It has a small library, a release list that exercises the language and subtitle columns, and a queue with stuck items.
- `make image` builds the Docker image. Add `--build-arg FFMPEG=false` to `docker build` to leave out ffmpeg.

## Sharing a development machine

Linux builds seed a fresh `web/node_modules` from the last matching local npm install in `$XDG_CACHE_HOME/roarr/npm` (default `~/.cache/roarr/npm`). Each checkout gets a private copy. Removing the local marker still forces npm to reinstall. Vite reuses matching Brotli files from the previous build.

On Linux with `flock`, Make admits one heavy command per user, or two when at least eight CPUs and 4 GiB are available and recent CPU pressure is below 10%. `make bench` reserves both slots and waits up to a minute for CPU pressure to fall. Without Linux pressure metrics the gate only coordinates participating commands. Wrap standalone jobs with `scripts/compute work <command>` or `scripts/compute bench <command>` to join the same queue. Other processes can still affect measurements.

## The lab

`make lab` starts a real Sonarr, Radarr, Prowlarr and qBittorrent in Docker, with seven fake Torznab indexers. No real tracker is contacted. `make lab-down` stops it. `lab/README.md` has the URLs, the credentials and the behaviour of each fake indexer.

## Check your change

- Run `make test`. It runs `go vet`, the Go tests, the TypeScript check and Vitest. The `image` GitHub Actions workflow runs it on each pull request and on each push to `main` or a version tag.
- For a change that can affect search speed, run `make lab`, then `make bench`, and compare the result with `main`. [docs/experiments.md](docs/experiments.md) tells what each column measures.
- For a change to watch-first downloads, run `make lab`, then `make swarm`. `lab/README.md` tells what it needs.
- For UI startup, accessibility and page diagnostics, [run Lighthouse](lab/README.md#lighthouse) against production builds with synthetic libraries.

## Browser property tests

`make bombadil` builds the UI and explores it for one minute with a fresh mock API on loopback. It ignores `ROARR_API`, so random actions such as Get, deletion and settings changes stay in the mock. Use Chrome or Chromium on your PATH. On Linux the runner also finds Playwright’s cached headless shell. If you need a browser, `npx playwright install chromium --only-shell` installs that shell.

`make bombadil-suite` starts six independent runs across the library, shows, movies, downloads and admin. Each run checks the initial data before exploration. The show scenario clicks Get once and waits for confirmation of the only missing aired episode outside the queue. In the other scenarios, the movie picker must show releases after all four indexers answer, and the phone layout must show the injected search error after one batch. Set `BOMBADIL_TIME=5m` for five minutes per run. Allow at least seven seconds so that pending checks can time out. The browser tests run separately from `make test`, which type-checks the specification.

After building, run these from `web/` to focus on a route or investigate a failure. Use the same starting path, mock settings and viewport for replay. For a trace from `make bombadil-suite`, also set `BOMBADIL_SUITE=1` to load its starting checks. Bombadil prints the temporary trace path at the end of each run. Replay is best effort because the UI and mock respond asynchronously.

```sh
BOMBADIL_PATH=/tv/1 npm run bombadil -- --width 390 --height 844 --time-limit 2m
npx bombadil browser inspect /tmp/example.bin
BOMBADIL_PATH=/tv/1 npm run bombadil -- --width 390 --height 844 --reproduce /tmp/example.bin
```

## Where to read first

- `AGENTS.md` has the architecture in one paragraph and the project rules.
- The header comment of `web/src/styles.css` tells how the UI must look: the colours, the state hues and the spacing. Read it before you change UI.
- `docs/` holds the architecture of each area and the reasons and constraints behind it. For example, [native-import.md](docs/native-import.md) tells how roarr downloads and imports without Sonarr and Radarr.

## Submit a change

- Write commit messages in English: `type(scope): description`. The scope is optional.
- Write the pull request title like a commit message: `type(scope): description`. Example: `feat(transcode): pause AV1 encoding and limit it to a weekly schedule`.
- Write the pull request body as the [pr skill](.agents/skills/pr/SKILL.md) describes.
- For a UI change, attach a before image and an after image. For motion, attach a video. Upload them to the pull request. Do not commit them.
- Verify a bug before you fix it. Fix only bugs that you verified.

## Releasing

Each tested `main` build publishes one amd64/arm64 image to
`ghcr.io/noxaur/roarr`. Look up its index digest with
`docker buildx imagetools inspect ghcr.io/noxaur/roarr:sha-<commit>`.
Both full and seven-character commit IDs work. The binary reports the full
commit even after promotion. PRs and `v*` tags only run checks under the
new workflow. Avoid tagging commits from before this change or rerunning
their publishing jobs. Those still use the old rules and can move `latest`.

To ship a build you've tried, open **Actions → Release stable → Run workflow**
on `main`. Enter its `sha256:…` index digest and a new version such as
`1.2.3`. This tags that exact image as `1.2.3`, `1.2`, `stable` and `latest`.
If interrupted, start a fresh run with the same digest and version.
Choose a newer commit and version than the last release. For a regression,
revert on `main` and promote the tested fix with a new patch number.
[Individual installs can roll back immediately](CONFIGURATION.md#image-updates).

For the one-time transition, enter the current `latest` digest and
`initialize` as the version. This only creates a missing `stable` alias.
