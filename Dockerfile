# Modules stage: downloads every module in go.mod once, for both the frontend
# and builder stages below. The module cache is plain source with nothing
# per-architecture, so it runs on the build host's own platform and a
# multi-arch build does not download under emulation.
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS modules
RUN apk add --no-cache git ca-certificates
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download

# Frontend stage: bundles internal/web/frontend into static/app.js with esbuild
# (a go.mod tool dependency), so the image never embeds a stale committed bundle.
# The output is plain JS, so it also runs on the build host's platform and a
# multi-arch build does not compile esbuild under emulation.
FROM --platform=$BUILDPLATFORM modules AS frontend
COPY internal/web/generate.go internal/web/
COPY internal/web/frontend internal/web/frontend
RUN go generate ./internal/web/generate.go

# Build stage: Use Alpine Linux for building
FROM golang:1.25-alpine AS builder

# Install build dependencies
RUN apk add --no-cache git ca-certificates

# Set working directory
WORKDIR /build

# Dependencies come from the shared modules stage instead of a second download
COPY --from=modules /go/pkg/mod /go/pkg/mod

# Copy source code
COPY . .

# Use the freshly bundled dashboard JS, not the committed copy.
COPY --from=frontend /build/internal/web/static/app.js internal/web/static/app.js

# Build arguments for version info and target platform
ARG VERSION=dev
ARG BUILD_TIME
ARG TARGETPLATFORM
ARG TARGETOS
ARG TARGETARCH

# Build the binary
# -ldflags="-s -w" strips debug info for smaller binary
# CGO_ENABLED=0 ensures static binary (required for distroless)
# TARGETOS and TARGETARCH are set by Docker buildx for multi-arch builds
# main.version is stamped purely via ldflags, so fall back to the root VERSION
# file when no build arg is supplied (e.g. a plain `docker compose up --build`).
# Leaving it as "dev" would silently disable update checks.
RUN \
  TARGETOS=${TARGETOS:-linux} \
  TARGETARCH=${TARGETARCH:-amd64} \
  BUILD_VERSION="${VERSION}" && \
  if [ -z "$BUILD_VERSION" ] || [ "$BUILD_VERSION" = "dev" ]; then \
    BUILD_VERSION="$(cat VERSION)"; \
  fi && \
  CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -ldflags="-s -w -X main.version=${BUILD_VERSION} -X main.buildTime=${BUILD_TIME}" \
    -trimpath \
    -o onwatch ./cmd/onwatch

# Verify the binary works (only if native build)
RUN ./onwatch --version || echo "Cross-compiled binary, skipping version check"

# Create data directory owned by nonroot user (UID 65532)
# Fixes permission errors with both bind mounts and named volumes
RUN mkdir -p /data && chown 65532:65532 /data

# Shell variant: Alpine-based image with /bin/sh for docker exec access
# Build with: docker build --target runtime-shell .
# See: https://github.com/onllm-dev/onWatch/issues/34
FROM alpine:3.21 AS runtime-shell

RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 65532 -S nonroot && \
    adduser -u 65532 -S -G nonroot -h /app nonroot

ARG VERSION=dev
LABEL maintainer="onllm-dev"
LABEL description="onWatch - Lightweight API quota tracker (shell variant)"
LABEL version="${VERSION:-dev}"

WORKDIR /app
COPY --from=builder /build/onwatch /app/onwatch
COPY --from=builder --chown=65532:65532 /data /data

EXPOSE 9211
ENV ONWATCH_DB_PATH=/data/onwatch.db \
    ONWATCH_PORT=9211 \
    ONWATCH_LOG_LEVEL=info

USER nonroot
ENTRYPOINT ["/app/onwatch"]

# Default runtime stage: Use distroless for minimal, secure image
# This is the last stage so "docker build ." (no --target) builds this
FROM gcr.io/distroless/static-debian12:nonroot AS runtime

ARG VERSION=dev
LABEL maintainer="onllm-dev"
LABEL description="onWatch - Lightweight API quota tracker for Anthropic, Codex, Synthetic, Z.ai, Copilot, MiniMax, Antigravity, and Gemini CLI"
LABEL version="${VERSION:-dev}"

WORKDIR /app
COPY --from=builder /build/onwatch /app/onwatch
COPY --from=builder --chown=65532:65532 /data /data

EXPOSE 9211
ENV ONWATCH_DB_PATH=/data/onwatch.db \
    ONWATCH_PORT=9211 \
    ONWATCH_LOG_LEVEL=info

# distroless has no shell, use exec form
ENTRYPOINT ["/app/onwatch"]
