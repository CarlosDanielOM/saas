# Standalone isolated image for the native Go dimacron worker experiment.
# Build context: cron-go-deepseek/ only.

FROM golang:1.25.14-alpine AS build

WORKDIR /src

# Native Go build: no C runtime, bounded parallelism for host safety.
# The BuildKit cache mount is optional and builder-only, and sharing=locked
# keeps concurrent builds of the same cache safe.
ENV CGO_ENABLED=0 \
    GOMAXPROCS=2 \
    GOOS=linux \
    GOTOOLCHAIN=local \
    GOFLAGS=-mod=readonly

COPY go.mod go.sum ./
RUN --mount=type=cache,id=dimacron-go-build,target=/root/.cache/go-build,sharing=locked \
    go mod download && go mod verify

COPY . .
# Keep the embedded widget catalog available to go:embed at compile time.
RUN test -s internal/widgets/dbd.json
RUN --mount=type=cache,id=dimacron-go-build,target=/root/.cache/go-build,sharing=locked \
    go build -mod=readonly -trimpath -buildvcs=false -p 2 -ldflags="-s -w" -o /cron ./cmd/cron

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

# Runtime needs for the ported cron workers:
# - ca-certificates, tzdata: TLS and timezone-aware schedules
# - ffmpeg: includes ffprobe and the drawtext filter (clip elapsed clock)
# - yt-dlp: Twitch clip/VOD downloads
# - python3: explicit runtime for the checks/verify.sh loopback Qdrant fixture
# - font-dejavu: source of /app/clip-clock.ttf, removed after copying
# BusyBox provides /bin/sh for saas-ops checks and helper scripts.
RUN apk add --no-cache \
        ca-certificates \
        tzdata \
        ffmpeg \
        yt-dlp \
        python3 && \
    apk add --no-cache --virtual .font-deps font-dejavu && \
    mkdir -p /app && \
    cp "$(find /usr/share/fonts -name DejaVuSansMono-Bold.ttf -print -quit)" /app/clip-clock.ttf && \
    apk del .font-deps && \
    addgroup -S -g 10001 dimacron && \
    adduser -S -D -H -u 10001 -G dimacron -s /sbin/nologin dimacron && \
    chmod 0755 /app /app/clip-clock.ttf && \
    chmod 1777 /tmp

# One Go scheduler task per process keeps the 31 workers and their children
# inside the lab's 512-task PID budget; jobs may override GOMAXPROCS if needed.
ENV GOMAXPROCS=1

WORKDIR /app

COPY --from=build /cron /app/cron
RUN chmod 0755 /app/cron

USER 10001:10001

CMD ["/app/cron"]
