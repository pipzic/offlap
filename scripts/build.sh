#!/bin/sh
# Builds offlap with the helpers for all systems inside. The result is dist/offlap, or
# dist/offlap-OS-ARCH for every system with --all.
set -eu
cd "$(dirname "$0")/.."
version=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
export CGO_ENABLED=0

build() { # OS ARCH OUTPUT PACKAGE
	GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$3" "$4"
}

mkdir -p dist
rm -f helpers/bin/*.gz
for system in linux-amd64 linux-arm64 darwin-arm64 darwin-amd64; do
	# The helper has no version inside: it changes only with its code.
	GOOS=${system%-*} GOARCH=${system#*-} go build -trimpath -buildvcs=false -ldflags "-s -w" -o "dist/helper-$system" ./cmd/offlap-helper
	gzip -9 -n -c "dist/helper-$system" >"helpers/bin/$system.gz"
	rm "dist/helper-$system"
done
if [ "${1:-}" = --all ]; then
	for system in linux-amd64 linux-arm64 darwin-arm64 darwin-amd64; do
		build "${system%-*}" "${system#*-}" "dist/offlap-$system" ./cmd/offlap
	done
else
	build "$(go env GOOS)" "$(go env GOARCH)" dist/offlap ./cmd/offlap
fi
ls -l dist
