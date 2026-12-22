FROM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOMAXPROCS=4
COPY go.mod *.go ./
COPY diagnostic ./diagnostic
COPY review ./review
RUN go vet . && go test . && go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/dimafx-server .

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
# Twitch and the public API are HTTPS: without this bundle every Bits checkout stays pending.
RUN apk add --no-cache ca-certificates
ENV NODE_ENV=production
COPY --from=build /out/dimafx-server /app/dimafx-server
USER 65534:65534
EXPOSE 8080
CMD ["/app/dimafx-server"]
