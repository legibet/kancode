#!/bin/sh
# Builds kancode-server, gzipped, for every platform it runs on, into the
# directory given. A KanCode built from source installs them from
# $KANCODE_SERVER_DIR; the release workflow publishes them.
set -eu
out=${1:?usage: build-server.sh <directory>}
mkdir -p "$out"
for platform in linux-amd64 linux-arm64 darwin-arm64; do
	CGO_ENABLED=0 GOOS=${platform%-*} GOARCH=${platform#*-} \
		go build -trimpath -ldflags="-s -w" -o "$out/kancode-server-$platform" ./cmd/kancode-server
	gzip -9 -n -f "$out/kancode-server-$platform"
done
