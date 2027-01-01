#!/usr/bin/env bash
set -e

VERSION="${VERSION:-$(cat VERSION 2>/dev/null || echo 0.9.9.74)}"

if [ ! -f go.sum ]; then
  echo "go.sum mancante, eseguo go mod tidy..."
  go mod tidy
fi

echo "Scaricamento dipendenze Go per nurigeul..."
go mod download

mkdir -p dist

echo "Compilazione per Linux (amd64)..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=${VERSION}" -o dist/nurigeul-linux-amd64 .

echo "Compilazione per Raspberry Pi / Linux ARM64..."
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=${VERSION}" -o dist/nurigeul-linux-arm64 .

echo "Compilazione per Raspberry Pi 2 / Linux ARMv7 32 bit..."
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=${VERSION}" -o dist/nurigeul-linux-armv7 .

echo "Compilazione per Windows (amd64)..."
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=${VERSION}" -o dist/nurigeul-windows-amd64.exe .

echo "Compilazione per macOS (Apple Silicon arm64)..."
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=${VERSION}" -o dist/nurigeul-darwin-arm64 .

echo "Compilazione per macOS (Intel amd64)..."
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -mod=readonly -ldflags="-s -w -buildid= -X main.appVersion=${VERSION}" -o dist/nurigeul-darwin-amd64 .

cp config.example.json dist/
echo "Fatto! Eseguibili nurigeul v${VERSION} pronti nella cartella dist/"
