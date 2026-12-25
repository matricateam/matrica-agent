#!/usr/bin/env bash
set -euo pipefail

version=${1:?usage: build-native.sh VERSION OUTPUT_DIR}
output=${2:?usage: build-native.sh VERSION OUTPUT_DIR}
if [[ ! "$version" =~ ^[[:alnum:]][[:alnum:].+-]*$ ]]; then
    echo "Invalid version: $version" >&2
    exit 2
fi

cd "$(git rev-parse --show-toplevel)"
if [[ -n "$(git status --porcelain --untracked-files=normal)" ]]; then
    echo "Build from a clean checkout." >&2
    exit 1
fi
sha=$(git rev-parse HEAD)
mkdir -p "$output"
output=$(cd "$output" && pwd)
stage=$(mktemp -d)
manifest=
trap 'if [[ -n "$manifest" ]]; then rm -f -- "$manifest"; fi; rm -rf -- "$stage"' EXIT

for target in linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 android/arm64; do
    os=${target%/*}
    arch=${target#*/}
    asset="matrica-agent-$version-$os-$arch"
    if [[ "$os" == windows ]]; then
        asset+=.exe
    fi
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -mod=readonly -trimpath \
        -ldflags "-X main.version=$version -X main.revision=$sha" \
        -o "$stage/$asset" ./cmd/matrica-agent
done

for arch in amd64 arm64; do
    manifest="cmd/matrica-agent/desktop_windows_$arch.syso"
    go run github.com/akavel/rsrc@v0.10.2 -arch "$arch" \
        -manifest scripts/windows-desktop.manifest -o "$manifest"
    CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -mod=readonly -trimpath -tags desktop \
        -ldflags "-H windowsgui -X main.version=$version -X main.revision=$sha" \
        -o "$stage/matrica-agent-$version-windows-desktop-$arch.exe" ./cmd/matrica-agent
    rm -f -- "$manifest"
    manifest=
done

printf 'version=%s\ncommit=%s\ngo=%s\n' "$version" "$sha" "$(go env GOVERSION)" > "$stage/BUILDINFO"
(
    cd "$stage"
    sha256sum matrica-agent-* BUILDINFO > SHA256SUMS
)
cp "$stage"/* "$output/"
