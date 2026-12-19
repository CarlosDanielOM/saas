FROM golang:1.25-alpine AS builder
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOMAXPROCS=1
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/cron ./cmd/cron
COPY internal ./internal
RUN --mount=type=cache,id=dimacron-trio-go125-build,target=/root/.cache/go-build,sharing=locked \
    go build -mod=readonly -trimpath -buildvcs=false -o /out/cron ./cmd/cron

FROM alpine:3.23
ENV GOMAXPROCS=1 NODE_ENV=production
WORKDIR /app
RUN apk add --no-cache ca-certificates tzdata python3 py3-pip ffmpeg font-dejavu \
    && pip3 install --no-cache-dir --break-system-packages yt-dlp \
    && cp "$(find /usr/share/fonts -name DejaVuSansMono-Bold.ttf -print -quit)" /app/clip-clock.ttf
RUN addgroup -g 10001 dimacronlab \
    && adduser -D -u 10001 -G dimacronlab -h /home/cron dimacronlab
COPY --from=builder /out/cron /app/cron
USER 10001:10001
CMD ["/app/cron"]
