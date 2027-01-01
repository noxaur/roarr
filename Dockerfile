# syntax=docker/dockerfile:1

# Use true for bundled FFmpeg, false to omit it or hardware for GPU support.
ARG FFMPEG=true
# The Intel overlay supplies a published roarr image to skip both builds.
ARG ROARR_SOURCE=build

# Web UI
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# Go binary with the UI embedded
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY --from=web /src/internal/webui/dist ./internal/webui/dist

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /roarr ./cmd/roarr \
    && mkdir -p /config

FROM ${ROARR_SOURCE} AS app

# FFmpeg
FROM gcr.io/distroless/static-debian12:nonroot AS ffmpeg-false

FROM ffmpeg-false AS ffmpeg-true
COPY --from=docker.io/mwader/static-ffmpeg:7.1.1 /ffmpeg /ffprobe /opt/ffmpeg/

FROM debian:trixie-slim AS ffmpeg-hardware
RUN sed -i 's/^Components: main$/Components: main non-free/' /etc/apt/sources.list.d/debian.sources \
    && apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        ca-certificates tzdata ffmpeg intel-media-va-driver-non-free \
    && rm -rf /var/lib/apt/lists/*
USER 65532:65532

# Final image
FROM ffmpeg-${FFMPEG}
ARG VERSION=dev
LABEL org.opencontainers.image.title="roarr" \
      org.opencontainers.image.description="Find shows and movies for your Jellyfin library" \
      org.opencontainers.image.source="https://github.com/noxaur/roarr" \
      org.opencontainers.image.version="${VERSION}"

COPY --from=app /roarr /roarr
COPY --from=app --chown=65532:65532 /config /config
ENV ROARR_DATA=/config PORT=3847 PATH="/opt/ffmpeg:${PATH}"
VOLUME /config
EXPOSE 3847
HEALTHCHECK --timeout=5s --start-period=5s CMD ["/roarr", "-healthcheck"]
ENTRYPOINT ["/roarr"]
