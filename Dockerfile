# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# ---- build ----
# Runs on the builder's own platform and cross-compiles, so building for another
# architecture does not run the Go compiler under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS build

WORKDIR /src

# Download modules first so dependency layers cache across source edits.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

# CGO is off because the SQLite driver is pure Go, which keeps the runtime image
# free of libc and lets the binary run on any base.
ENV CGO_ENABLED=0
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/redrx ./cmd/redrx

# ---- runtime ----
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Links the GHCR package to this repository, also for images built by hand.
LABEL org.opencontainers.image.source=https://github.com/arumes31/redrx

# ca-certificates is needed to fetch the phishing blocklists over HTTPS;
# tzdata so timestamps render correctly outside UTC.
# Alpine mirrors replace superseded package revisions. Resolve security updates
# from the pinned release's repositories; the image scan verifies the result.
# APK_REFRESH is part of the command so that changing it re-runs the upgrade:
# the base digest is unchanged when Alpine patches a package, so a cached layer
# would otherwise keep shipping the old one. Bump the date to pick up fixes.
ARG APK_REFRESH=2026-12-11
RUN echo "packages as of ${APK_REFRESH}" \
    && apk upgrade --no-cache \
    && apk add --no-cache ca-certificates tzdata wget \
    && addgroup -S -g 10001 redrx \
    && adduser -S -D -H -u 10001 -G redrx redrx \
    && install -d -o 10001 -g 10001 -m 0750 /app/db /app/data

WORKDIR /app
COPY --from=build /out/redrx /usr/local/bin/redrx

# HTML templates and static assets are compiled into the binary, so nothing
# else needs to be copied.

USER 10001:10001

ENV BASE_DOMAIN=short.example.com \
    EXPIRY_HOURS=24 \
    SHORT_CODE_LENGTH=6 \
    DEFAULT_QR_COLOR=black \
    DEFAULT_QR_BACKGROUND=white \
    LISTEN_ADDR=:5000

EXPOSE 5000

# Probe whatever LISTEN_ADDR binds. A wildcard or empty host is reached over
# loopback; an explicit host is probed directly.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD host="${LISTEN_ADDR%:*}"; port="${LISTEN_ADDR##*:}"; \
        case "$host" in ''|'0.0.0.0'|'[::]'|'::') host='127.0.0.1' ;; esac; \
        wget -qO- "http://$host:$port/health" >/dev/null || exit 1

ENTRYPOINT ["redrx"]
