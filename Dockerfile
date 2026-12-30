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
    chmod 1777 /out/rootfs/tmp; \
    mkdir -p /out/rootfs/etc; \
    printf 'bonnyread:x:65532:\n' > /out/rootfs/etc/group

FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm AS go
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api ./api
COPY cmd ./cmd
COPY internal ./internal
COPY web/*.go ./web/
COPY --from=web /src/web/build ./web/build
COPY scripts/build-ldflags scripts/check-licenses ./scripts/
COPY build/licenses ./build/licenses
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" \
    go build -trimpath -o /out/fixture ./cmd/fixture
# Licence report and texts for every shipped Go module and bundled tool (D5, RDM-024).
COPY --from=tools /out/bundled-tools.tsv /tmp/bundled-tools.tsv
RUN ./scripts/check-licenses /out/licenses /tmp/bundled-tools.tsv

FROM go AS binary
ARG BONNYREAD_REQUIRE_PROJECT_KEYS=0
# Only the release link step sees the BuildKit secrets. Keep its Go cache
# temporary and suppress Go diagnostics, which can include linker flags.
RUN --mount=type=secret,id=tvdb_api_key,env=BONNYREAD_TVDB_API_KEY \
    --mount=type=secret,id=tmdb_api_key,env=BONNYREAD_TMDB_API_KEY \
    set -eu; \
    export CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}"; \
    if [ "$BONNYREAD_REQUIRE_PROJECT_KEYS" = 1 ]; then \
        ldflags=$(./scripts/build-ldflags); \
        unset BONNYREAD_TVDB_API_KEY BONNYREAD_TMDB_API_KEY; \
        GOCACHE=$(mktemp -d); export GOCACHE; \
        trap 'rm -rf "$GOCACHE"' EXIT; \
        if ! go build -trimpath -tags webui -ldflags "$ldflags" -o /out/bonnyread ./cmd/bonnyread >/dev/null 2>&1; then \
            echo 'Failed to link the release binary with project keys' >&2; exit 1; \
        fi; \
    else \
        unset BONNYREAD_TVDB_API_KEY BONNYREAD_TMDB_API_KEY; \
        go build -trimpath -tags webui -o /out/bonnyread ./cmd/bonnyread; \
    fi

FROM scratch
COPY --from=go /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
# Static tools, a 65532-owned /data and a sticky world-writable /tmp.
COPY --from=tools /out/rootfs/ /
COPY --from=go /out/licenses /usr/share/licenses/bonnyread
COPY --from=binary /out/bonnyread /bonnyread
COPY --from=go /out/fixture /fixture
# DEP-043. The state directory defaults to $BONNYREAD_DATA_DIR/state.
ENV PATH=/usr/bin \
    BONNYREAD_DATA_DIR=/data \
    BONNYREAD_HTTP_ADDR=0.0.0.0:7979
USER 65532:65532
# Print the first-Owner setup URL while no Owner exists (API-100).
ENV BONNYREAD_SETUP_URL_LOG=true
EXPOSE 7979 9979
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s --retries=3 CMD ["/bonnyread", "healthcheck"]
ENTRYPOINT ["/bonnyread"]
