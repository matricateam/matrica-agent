#!/usr/bin/env bash
set -euo pipefail

version=${1:?usage: build-macos-app.sh VERSION OUTPUT_DIR}
output=${2:?usage: build-macos-app.sh VERSION OUTPUT_DIR}
if [[ ! "$version" =~ ^[[:alnum:]][[:alnum:].+-]*$ ]]; then
    echo "Invalid version: $version" >&2
    exit 2
fi

if [[ $(uname -s) != Darwin ]]; then
    echo 'Build the macOS desktop application on macOS with Xcode Command Line Tools.' >&2
    exit 1
fi

cd "$(git rev-parse --show-toplevel)"
if [[ -n "$(git status --porcelain --untracked-files=normal)" ]]; then
    echo 'Build from a clean checkout.' >&2
    exit 1
fi

sha=$(git rev-parse HEAD)
arch=$(go env GOHOSTARCH)
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
app="$stage/Matrica Agent.app"
exe="$app/Contents/MacOS/matrica-agent"
mkdir -p "$app/Contents/MacOS" "$output"
cp scripts/macos-app.plist "$app/Contents/Info.plist"
if [[ "$version" =~ ^v([0-9]+\.[0-9]+\.[0-9]+) ]]; then
    /usr/libexec/PlistBuddy -c "Add :CFBundleShortVersionString string ${BASH_REMATCH[1]}" "$app/Contents/Info.plist"
fi

MACOSX_DEPLOYMENT_TARGET=12.0 CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" go build \
    -mod=readonly -trimpath -tags desktop -ldflags "-X main.version=$version -X main.revision=$sha" \
    -o "$exe" ./cmd/matrica-agent
codesign --force --sign - "$app"
codesign --verify --strict "$app"
"$exe" version | grep -Fx "matrica-agent $version ($sha) darwin/$arch"
ditto -c -k --keepParent "$app" "$output/matrica-agent-$version-macos-desktop-$arch.zip"
