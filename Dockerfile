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
COPY cmd ./cmd
COPY internal ./internal
COPY web/*.go ./web/
COPY --from=web /src/web/build ./web/build
RUN CGO_ENABLED=0 go build -trimpath -tags webui -o /out/bonnyread ./cmd/bonnyread \
    && CGO_ENABLED=0 go build -trimpath -o /out/fixture ./cmd/fixture

FROM scratch
COPY --from=go /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=go /out/bonnyread /bonnyread
COPY --from=go /out/fixture /fixture
USER 65532:65532
EXPOSE 7979
ENTRYPOINT ["/bonnyread"]
