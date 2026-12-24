FROM node:24.22.3-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY api /src/api
COPY web ./
RUN npm run build

FROM golang:1.27.4-bookworm AS go
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api/openapi ./api/openapi
COPY cmd ./cmd
COPY internal ./internal
COPY web/*.go ./web/
COPY --from=web /src/web/build ./web/build
COPY scripts/build-ldflags ./scripts/build-ldflags
# Project metadata keys (MET-086) arrive only as optional BuildKit secrets, so
# they never enter a build argument, the image history or a layer other than
# the binary. Without the secrets the image has no project keys.
RUN --mount=type=secret,id=tvdb_api_key,required=false \
    --mount=type=secret,id=tmdb_api_key,required=false \
    set -eu; \
    if [ -s /run/secrets/tvdb_api_key ]; then BONNYREAD_TVDB_API_KEY=$(cat /run/secrets/tvdb_api_key); export BONNYREAD_TVDB_API_KEY; fi; \
    if [ -s /run/secrets/tmdb_api_key ]; then BONNYREAD_TMDB_API_KEY=$(cat /run/secrets/tmdb_api_key); export BONNYREAD_TMDB_API_KEY; fi; \
    ldflags=$(./scripts/build-ldflags); \
    CGO_ENABLED=0 go build -trimpath -tags webui -ldflags "$ldflags" -o /out/bonnyread ./cmd/bonnyread; \
    CGO_ENABLED=0 go build -trimpath -o /out/fixture ./cmd/fixture

FROM scratch
COPY --from=go /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=go /out/bonnyread /bonnyread
COPY --from=go /out/fixture /fixture
USER 65532:65532
EXPOSE 7979
ENTRYPOINT ["/bonnyread"]
