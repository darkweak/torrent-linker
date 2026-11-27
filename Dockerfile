# syntax=docker/dockerfile:1
# Un binaire Go statique + MediaInfo (pour les .nfo vidéo et audio des uploads C411).
FROM --platform=$BUILDPLATFORM golang:1.27.1-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/torrentlinker ./cmd/torrentlinker

FROM alpine:3.23
RUN apk add --no-cache mediainfo ca-certificates tzdata \
 && addgroup -g 1000 torrentlinker && adduser -D -u 1000 -G torrentlinker -h /config torrentlinker \
 && mkdir -p /config && chown 1000:1000 /config
COPY --from=build /out/torrentlinker /usr/local/bin/torrentlinker
ENV TL_CONFIG_DIR=/config TL_WEB_PORT=8787 LC_ALL=C.UTF-8 LANG=C.UTF-8
USER 1000:1000
VOLUME ["/config"]
EXPOSE 8787
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["torrentlinker", "healthcheck"]
ENTRYPOINT ["torrentlinker"]
