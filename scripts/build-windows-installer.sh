#!/usr/bin/env bash
# Build the Windows amd64 desktop binary and wrap it in an NSIS installer.
#
# This is the macOS/Linux-friendly path: scripts/build-windows-amd64.sh does
# the CGO cross-compile, then makensis creates a normal Windows setup .exe.
#
# Requirements:
#   - Everything from scripts/build-windows-amd64.sh
#   - NSIS (macOS: brew install makensis; Debian/Ubuntu: apt install nsis)
#
# The Wails CLI must be installed with CGO disabled (see build-windows-amd64.sh)
# so a Linux runner does not require GTK4/WebKit development packages.
#
# Environment:
#   INSTALL_SCOPE=machine|user   Install for all users (UAC) or just the
#                                current user (default: machine).
#   DEBUG_BUILD=0|1              1 keeps the Debug tools in the app (default:
#                                0, a release build without debug tools).
#
# Output: bin/pedalbox-amd64-installer.exe
set -euo pipefail

cd "$(dirname "$0")/.."

ROOT="$PWD"
NSIS_DIR="$ROOT/build/windows/nsis"
APP_EXE="$ROOT/bin/pedalbox.exe"
INSTALLER="$ROOT/bin/pedalbox-amd64-installer.exe"
INSTALL_SCOPE="${INSTALL_SCOPE:-machine}"
FILE_VERSION="${FILE_VERSION:-}"

need() {
	command -v "$1" >/dev/null 2>&1 || {
		echo "error: $1 not found in PATH" >&2
		exit 1
	}
}

case "$INSTALL_SCOPE" in
machine | user) ;;
*)
	echo "error: INSTALL_SCOPE must be 'machine' or 'user', got '$INSTALL_SCOPE'" >&2
	exit 1
	;;
esac

need makensis
need wails3

echo "==> building the Windows application"
"$ROOT/scripts/build-windows-amd64.sh"

echo "==> preparing the WebView2 bootstrapper"
wails3 generate webview2bootstrapper -dir "$NSIS_DIR"

echo "==> building the NSIS installer (scope=$INSTALL_SCOPE)"
rm -f "$INSTALLER"
MAKENSIS_ARGS=(-DARG_WAILS_AMD64_BINARY="$APP_EXE")
if [ "$INSTALL_SCOPE" = "user" ]; then
	MAKENSIS_ARGS+=(-DWAILS_INSTALL_SCOPE=user -DREQUEST_EXECUTION_LEVEL=user)
fi
if [ -n "$FILE_VERSION" ]; then
	MAKENSIS_ARGS+=(-DINFO_PRODUCTVERSION="$FILE_VERSION")
fi
(
	cd "$NSIS_DIR"
	makensis "${MAKENSIS_ARGS[@]}" project.nsi
)

if [ ! -f "$INSTALLER" ]; then
	echo "error: expected installer was not created: $INSTALLER" >&2
	exit 1
fi

echo "==> done"
ls -lh "$INSTALLER"
if command -v shasum >/dev/null 2>&1; then
	shasum -a 256 "$INSTALLER"
fi
