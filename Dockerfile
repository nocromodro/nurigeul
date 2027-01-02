# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
ARG TARGETOS=linux
ARG TARGETARCH
ARG TARGETVARIANT
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    GOARM=$(echo "$TARGETVARIANT" | sed 's/^v//') \
    go build -trimpath -mod=readonly \
    -ldflags="-s -w -buildid= -X main.appVersion=$VERSION" \
    -o /out/nurigeul .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
 && addgroup -S nurigeul && adduser -S -G nurigeul nurigeul \
 && mkdir -p /data && chown nurigeul:nurigeul /data
COPY --from=build /out/nurigeul /usr/local/bin/nurigeul
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod +x /usr/local/bin/docker-entrypoint.sh
USER nurigeul
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080
ENTRYPOINT ["docker-entrypoint.sh"]
