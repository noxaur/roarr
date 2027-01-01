VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

heavy := build web test test-go bombadil bombadil-suite lab bench swarm image
.PHONY: $(heavy) lab-down
.DEFAULT_GOAL := build

# Preserve Make's dependency graph across all requested goals.
goals := $(filter $(heavy),$(or $(MAKECMDGOALS),build))
mode := $(if $(filter bench swarm,$(goals)),bench,work)
ifeq ($(ROARR_ADMITTED):$(mode),work:bench)
$(error Run benchmarks outside an admitted work command)
endif
ifneq ($(if $(ROARR_ADMITTED),,$(goals)),)
.PHONY: admitted
$(goals): admitted
admitted:
	+@scripts/compute $(mode) $(MAKE) --no-print-directory $(goals)
else
ifeq ($(mode),bench)
.NOTPARALLEL:
endif

## build: web UI + single binary into ./bin/roarr
build: web
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/roarr ./cmd/roarr

web:
	cd web && node build.mjs

test: test-go
	cd web && npm run typecheck && npm test

test-go:
	go test -vet=all ./...

bombadil: web
	cd web && npm run bombadil

bombadil-suite: export BOMBADIL_SUITE = 1
bombadil-suite: web
	cd web && npm run bombadil
	cd web && BOMBADIL_PATH=/tv/1 npm run bombadil
	cd web && BOMBADIL_PATH=/movie/12?pick=1 MOCK_LATENCY=250 npm run bombadil
	cd web && BOMBADIL_PATH=/admin#connections npm run bombadil
	cd web && BOMBADIL_PATH=/downloads MOCK_LATENCY=250 npm run bombadil -- --width 390 --height 844
	cd web && BOMBADIL_PATH=/tv/3?pick=1 MOCK_SEARCH_ERROR="mock indexer failure" npm run bombadil -- --width 390 --height 844

image:
	docker build --build-arg VERSION=$(VERSION) -t roarr:$(VERSION) .

## lab: real Sonarr/Radarr/Prowlarr/qBittorrent + fake indexers (see lab/README.md)
lab:
	sh lab/scripts/seed-config.sh
	docker compose -f lab/docker-compose.yml up -d --build
	python3 lab/scripts/bootstrap.py

bench:
	go run ./lab/bench -n 5

PACK := $(file <lab/swarm/pack.txt)
PAYLOAD := lab/state/swarm/payload/$(PACK)
TORRENTS := lab/state/torrents/$(PACK).torrent lab/state/torrents/index.json

## swarm: watch-first download-order experiment on the running lab (see lab/README.md)
swarm: $(TORRENTS)
	docker compose -f lab/docker-compose.yml --profile swarm up -d
	python3 lab/swarm/experiment.py 2

$(TORRENTS) &: $(PAYLOAD) lab/swarm/maketorrent.py
	uv run --with torf python lab/swarm/maketorrent.py
	docker compose -f lab/docker-compose.yml restart mockindexer

$(PAYLOAD): lab/swarm/generate.sh
	@if [ -e "$@" ]; then \
	  echo "Generator changed. Stop seeding the old pack and move $@ out of the payload directory before rebuilding." >&2; \
	  exit 1; \
	fi
	mkdir -p "$@.tmp"
	docker run --rm -i --network none -v "$(CURDIR)/$@.tmp:/out" -w /out \
	  --entrypoint sh lscr.io/linuxserver/ffmpeg -s "$(PACK)" < lab/swarm/generate.sh
	mv "$@.tmp" "$@"

endif

lab-down:
	docker compose -f lab/docker-compose.yml --profile swarm --profile full down
