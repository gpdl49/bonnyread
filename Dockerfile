# syntax=docker/dockerfile:1
# Every build stage runs on the build platform and cross-compiles, so each
# target platform builds at native speed (DEP-040, DEP-044).
FROM --platform=$BUILDPLATFORM node:24.22.3-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY api /src/api
COPY web ./
RUN npm run build

# Bundled native tools (DEP-041, ARC-055): statically linked ffprobe and fpcalc
# cross-compiled on the build platform from pinned, checksummed releases.
# FFmpeg is LGPL-only with native components and no external libraries; the
# script fails the build on any licence that is not cleared for AGPL-3.0
# distribution (RDM-024), so such a tool is never shipped.
FROM --platform=$BUILDPLATFORM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c AS tools
ARG BUILDARCH
ARG TARGETARCH
RUN set -eu; \
    case "$TARGETARCH" in amd64) cross=amd64 ;; arm64) cross=arm64 ;; arm) cross=armhf ;; *) cross= ;; esac; \
    packages="build-essential cmake pkg-config xz-utils"; \
    if [ "$TARGETARCH" != "$BUILDARCH" ] && [ -n "$cross" ]; then packages="$packages crossbuild-essential-$cross"; fi; \
    apt-get update; \
    apt-get install -y --no-install-recommends $packages; \
    rm -rf /var/lib/apt/lists/*
ADD --checksum=sha256:4ac09a40b68b0d5328c195b264ed92021d821bfc26dfba80c3be25c47aec2e3a \
    https://ffmpeg.org/releases/ffmpeg-8.0.4.tar.xz /src/tools/
ADD --checksum=sha256:d54ada62c16b2db396d3251ec54fc7a58909c163131a1cfcf7fa6407dbc14360 \
    https://github.com/acoustid/chromaprint/releases/download/v1.6.2/chromaprint-1.6.2.tar.gz /src/tools/
COPY build/licenses/allowed.txt /src/allowed.txt
COPY scripts/build-image-tools /usr/local/bin/build-image-tools
RUN set -eu; \
    build-image-tools "$TARGETARCH" /src/tools /out/rootfs /out/bundled-tools.tsv /src/allowed.txt; \
    mkdir -p /out/rootfs/data /out/rootfs/tmp; \
    chown 65532:65532 /out/rootfs/data; \
    chmod 0750 /out/rootfs/data; \
    chmod 1777 /out/rootfs/tmp

FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm AS go
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api/openapi ./api/openapi
COPY cmd ./cmd
COPY internal ./internal
COPY web/*.go ./web/
COPY --from=web /src/web/build ./web/build
COPY scripts/build-ldflags scripts/check-licenses ./scripts/
COPY build/licenses ./build/licenses
# Project metadata keys (MET-086) arrive only as optional BuildKit secrets, so
# they never enter a build argument, the image history or a layer other than
# the binary. Without the secrets the image has no project keys.
RUN --mount=type=secret,id=tvdb_api_key,required=false \
    --mount=type=secret,id=tmdb_api_key,required=false \
    set -eu; \
    if [ -s /run/secrets/tvdb_api_key ]; then BONNYREAD_TVDB_API_KEY=$(cat /run/secrets/tvdb_api_key); export BONNYREAD_TVDB_API_KEY; fi; \
    if [ -s /run/secrets/tmdb_api_key ]; then BONNYREAD_TMDB_API_KEY=$(cat /run/secrets/tmdb_api_key); export BONNYREAD_TMDB_API_KEY; fi; \
    ldflags=$(./scripts/build-ldflags); \
    export CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}"; \
    go build -trimpath -tags webui -ldflags "$ldflags" -o /out/bonnyread ./cmd/bonnyread; \
    go build -trimpath -o /out/fixture ./cmd/fixture
# Licence report and texts for every shipped Go module and bundled tool (D5, RDM-024).
COPY --from=tools /out/bundled-tools.tsv /tmp/bundled-tools.tsv
RUN ./scripts/check-licenses /out/licenses /tmp/bundled-tools.tsv

FROM scratch
COPY --from=go /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
# Static tools, a 65532-owned /data and a sticky world-writable /tmp.
COPY --from=tools /out/rootfs/ /
COPY --from=go /out/licenses /usr/share/licenses/bonnyread
COPY --from=go /out/bonnyread /bonnyread
COPY --from=go /out/fixture /fixture
# DEP-043. The state directory defaults to $BONNYREAD_DATA_DIR/state.
ENV PATH=/usr/bin \
    BONNYREAD_DATA_DIR=/data \
    BONNYREAD_LISTEN=0.0.0.0:7979
USER 65532:65532
# Print the first-Owner setup URL while no Owner exists (API-100).
ENV SETUP_URL_LOG=true
EXPOSE 7979 9979
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s --retries=3 CMD ["/bonnyread", "healthcheck"]
ENTRYPOINT ["/bonnyread"]
