#!/usr/bin/env bash
# Cross-compile the Windows amd64 (Intel/AMD) desktop app from macOS or Linux.
#
# Requirements:
#   - Go 1.26+
#   - Wails v3 CLI: CGO_ENABLED=0 go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
#   - Node 20+
#   - mingw-w64 (macOS: brew install mingw-w64; Debian/Ubuntu: apt install mingw-w64)
#
# Environment:
#   DEBUG_BUILD=1   Keep the Debug panel, raw commands, USB trace viewer,
#                   diagnostic export and --debug log flag (adds the `debug`
#                   build tag). Default 0: a release build without debug tools.
#
# Output: bin/pedalbox.exe
set -euo pipefail

cd "$(dirname "$0")/.."

CC_WIN="${CC_WIN:-x86_64-w64-mingw32-gcc}"
CXX_WIN="${CXX_WIN:-x86_64-w64-mingw32-g++}"
GOAMD64="${GOAMD64:-v1}"
APP_VERSION="${APP_VERSION:-}"
FILE_VERSION="${FILE_VERSION:-}"
DEBUG_BUILD="${DEBUG_BUILD:-0}"

case "$DEBUG_BUILD" in
0) BUILD_TAGS="production" ;;
1) BUILD_TAGS="production,debug" ;;
*)
	echo "error: DEBUG_BUILD must be 0 or 1, got '$DEBUG_BUILD'" >&2
	exit 1
	;;
esac

need() {
	command -v "$1" >/dev/null 2>&1 || {
		echo "error: $1 not found in PATH" >&2
		exit 1
	}
}

need go
need npm
need wails3
need "$CC_WIN"
need "$CXX_WIN"

echo "==> building frontend"
npm --prefix frontend ci
npm --prefix frontend run build

echo "==> generating Windows resources"
INFO_JSON="build/windows/info.json"
INFO_TMP=""
if [ -n "$FILE_VERSION" ]; then
	INFO_TMP="$(mktemp "${TMPDIR:-/tmp}/pedalbox-info.XXXXXX")"
	sed \
		-e "s/\"file_version\": \"[^\"]*\"/\"file_version\": \"$FILE_VERSION\"/" \
		-e "s/\"product_version\": \"[^\"]*\"/\"product_version\": \"$FILE_VERSION\"/" \
		-e "s/\"FileVersion\": \"[^\"]*\"/\"FileVersion\": \"$FILE_VERSION\"/" \
		-e "s/\"ProductVersion\": \"[^\"]*\"/\"ProductVersion\": \"$FILE_VERSION\"/" \
		"$INFO_JSON" >"$INFO_TMP"
	INFO_JSON="$INFO_TMP"
fi

SYSO="wails_windows_amd64.syso"
cleanup() {
	rm -f "$SYSO"
	if [ -n "$INFO_TMP" ]; then
		rm -f "$INFO_TMP"
	fi
}
trap cleanup EXIT
wails3 generate syso \
	-arch amd64 \
	-icon build/windows/icon.ico \
	-manifest build/windows/wails.exe.manifest \
	-info "$INFO_JSON" \
	-out "$SYSO"

echo "==> cross-compiling Windows amd64 (tags=$BUILD_TAGS)"
mkdir -p bin
LDFLAGS="-w -s -H windowsgui"
if [ -n "$APP_VERSION" ]; then
	LDFLAGS="$LDFLAGS -X main.version=$APP_VERSION"
fi
CGO_ENABLED=1 \
GOOS=windows \
GOARCH=amd64 \
GOAMD64="$GOAMD64" \
CC="$CC_WIN" \
CXX="$CXX_WIN" \
go build \
	-tags "$BUILD_TAGS" \
	-trimpath \
	-buildvcs=false \
	-ldflags="$LDFLAGS" \
	-o bin/pedalbox.exe \
	.

echo "==> cross-compiling pedalctl"
CGO_ENABLED=1 \
GOOS=windows \
GOARCH=amd64 \
GOAMD64="$GOAMD64" \
CC="$CC_WIN" \
CXX="$CXX_WIN" \
go build \
	-trimpath \
	-buildvcs=false \
	-ldflags="-w -s" \
	-o bin/pedalctl.exe \
	./cmd/pedalctl

echo "==> done"
ls -lh bin/pedalbox.exe bin/pedalctl.exe
if command -v file >/dev/null 2>&1; then
	file bin/pedalbox.exe bin/pedalctl.exe
fi
