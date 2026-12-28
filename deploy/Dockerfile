# ==============================================================================
# Stage 1: Cross-compile static Go binary on host BUILDPLATFORM (no QEMU needed)
# Supports linux/amd64 and linux/arm64
# ==============================================================================
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder
WORKDIR /src

RUN apk add --no-cache ca-certificates tzdata

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG APP_VERSION=""

COPY go.mod go.sum* ./
RUN go mod download 2>/dev/null || true

COPY VERSION version.go ./
COPY cmd/mksimple ./cmd/mksimple

RUN VER="${APP_VERSION:-$(tr -d '[:space:]' < VERSION)}" && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
    go build -trimpath -ldflags="-s -w -X main.Version=${VER}" -o /out/mksimple ./cmd/mksimple

# ==============================================================================
# Stage 2: Minimal Alpine runtime (no RUN in target stage -> native multi-arch)
# ==============================================================================
FROM alpine:3.20

ARG APP_VERSION="dev"
LABEL org.opencontainers.image.title="mksimple" \
      org.opencontainers.image.description="Zero-build, single-file documentation viewer and search indexer" \
      org.opencontainers.image.source="https://github.com/rodrmigu/mksimple" \
      org.opencontainers.image.version="${APP_VERSION}"

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo

WORKDIR /srv/mksimple
COPY --from=builder /out/mksimple /usr/local/bin/mksimple
COPY web/index.html /srv/mksimple/index.html

ENV DOCS_ROOT=/opt/docs \
    WEB_INDEX=/srv/mksimple/index.html \
    LISTEN_ADDR=:8080

EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mksimple"]
