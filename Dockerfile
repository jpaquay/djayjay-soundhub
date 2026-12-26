# Multi-stage, multi-target Dockerfile for DJayJay SoundHub (by netdev)
# Targets:
#   - cloud : minimal scratch image (~30 MB) for Cloud Run / browser-native + GCS mode
#   - full  : Alpine + static ffmpeg for local/home-server transcoding & live relay

ARG TARGETARCH=amd64

FROM --platform=${BUILDPLATFORM:-linux/amd64} golang:1.26-alpine AS builder
ARG TARGETARCH=amd64

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /build/djayjay ./cmd/djayjay \
    && mkdir -p /build/data /build/cache /build/music /build/tmp \
    && chmod 1777 /build/tmp

# ------------------------------------------------------------------------------
# Target 1: cloud (FROM scratch, zero shell, readOnlyRootFilesystem-ready)
# ------------------------------------------------------------------------------
FROM scratch AS cloud

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo
COPY --from=builder /build/djayjay /app/djayjay
COPY --from=builder --chown=65532:65532 /build/data /data
COPY --from=builder --chown=65532:65532 /build/cache /.cache
COPY --from=builder --chown=65532:65532 /build/tmp /tmp

WORKDIR /app
USER 65532:65532

ENV DJAYJAY_MODE=cloud
ENV PORT=8888
ENV DJAYJAY_PORT=8888
ENV DJAYJAY_STREAM_PORT=0
ENV DJAYJAY_DATA_DIR=/data
ENV DJAYJAY_CACHE_DIR=/.cache
EXPOSE 8888

ENTRYPOINT ["/app/djayjay"]

# ------------------------------------------------------------------------------
# Target 2: full (Alpine 3.21 + FFmpeg for transcoding & live PCM->MP3 relay)
# ------------------------------------------------------------------------------
FROM alpine:3.21 AS full

RUN apk add --no-cache ca-certificates tzdata ffmpeg \
    && mkdir -p /app /data /.cache /music /tmp \
    && chown -R 65532:65532 /app /data /.cache /music \
    && chmod 1777 /tmp

COPY --from=builder /build/djayjay /app/djayjay

WORKDIR /app
USER 65532:65532

ENV DJAYJAY_MODE=local
ENV DJAYJAY_PORT=8888
ENV DJAYJAY_STREAM_PORT=8889
ENV DJAYJAY_DATA_DIR=/data
ENV DJAYJAY_CACHE_DIR=/.cache
ENV DJAYJAY_MEDIA_ROOT=/music
EXPOSE 8888 8889

ENTRYPOINT ["/app/djayjay"]
