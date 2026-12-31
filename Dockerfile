# syntax=docker/dockerfile:1
# The default distroless image bundles static ffmpeg and ffprobe.
# Use FFMPEG=false to omit them or FFMPEG=hardware for GPU support on amd64.

ARG FFMPEG=true

FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/roarr ./cmd/roarr \
 && mkdir -p /out/config

# Only the two binaries are taken: the upstream image also ships docs, fonts
# and config files (about 29 MB uncompressed) that roarr does not need.
FROM docker.io/mwader/static-ffmpeg:7.1.1 AS ffmpeg-src
FROM gcr.io/distroless/static-debian12:nonroot AS runtime-false
FROM runtime-false AS runtime-true
COPY --from=ffmpeg-src /ffmpeg /ffprobe /opt/ffmpeg/

# VA-API needs shared libraries and the full Intel media driver for encoding.
FROM debian:trixie-slim AS runtime-hardware
RUN sed -i 's/^Components: main$/Components: main non-free/' /etc/apt/sources.list.d/debian.sources \
 && apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates tzdata ffmpeg intel-media-va-driver-non-free \
 && rm -rf /var/lib/apt/lists/*
USER 65532:65532

FROM runtime-${FFMPEG}
ARG VERSION=dev
LABEL org.opencontainers.image.title="roarr" \
      org.opencontainers.image.description="One fast UI for Sonarr, Radarr, Prowlarr, Seerr and Jellyfin" \
      org.opencontainers.image.source="https://github.com/noxaur/roarr" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/roarr /roarr
COPY --from=build --chown=65532:65532 /out/config /config
ENV ROARR_DATA=/config PORT=3847 \
    PATH=/opt/ffmpeg:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
VOLUME /config
EXPOSE 3847
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/roarr", "-healthcheck"]
ENTRYPOINT ["/roarr"]
