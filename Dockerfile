# syntax=docker/dockerfile:1
# The web and Go stages run on the build platform and cross-compile, so only
# the Alpine tools stage runs per target platform (DEP-040, DEP-044).
FROM --platform=$BUILDPLATFORM node:24.22.3-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY api /src/api
COPY web ./
RUN npm run build

# Bundled native tools (DEP-041, ARC-055): ffprobe and fpcalc from the pinned
# Alpine base, copied with exactly the shared libraries they load. The script
# fails the build when any copied file carries a licence that is not cleared
# for AGPL-3.0 distribution (RDM-024), so such a tool is never shipped.
FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2 AS tools
RUN apk add --no-cache 'ffmpeg~8.0' 'chromaprint~1.6'
COPY build/licenses/allowed.txt /tmp/allowed.txt
COPY scripts/image-bundle-tools /usr/local/bin/image-bundle-tools
RUN set -eu; \
    image-bundle-tools /out/rootfs /out/bundled-tools.tsv /tmp/allowed.txt ffprobe fpcalc; \
    ffprobe -hide_banner -version >/dev/null; \
    fpcalc -version >/dev/null; \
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
# Tools, their libraries, a 65532-owned /data and a sticky world-writable /tmp.
COPY --from=tools /out/rootfs/ /
COPY --from=go /out/licenses /usr/share/licenses/bonnyread
COPY --from=go /out/bonnyread /bonnyread
COPY --from=go /out/fixture /fixture
# DEP-043. The state directory defaults to $BONNYREAD_DATA_DIR/state.
ENV PATH=/usr/bin \
    BONNYREAD_DATA_DIR=/data \
    BONNYREAD_LISTEN=0.0.0.0:7979
USER 65532:65532
EXPOSE 7979 9979
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s --retries=3 CMD ["/bonnyread", "healthcheck"]
ENTRYPOINT ["/bonnyread"]
