#!/bin/sh
# Install the deployable binary from the latest GitHub release:
#   curl -fsSL https://github.com/TheHSI-HQ/Deployable/releases/latest/download/install.sh | sh
# Env: ONEBOX_REPO (default TheHSI-HQ/Deployable), ONEBOX_VERSION (default latest),
#      PREFIX (default /usr/local/bin)
set -eu

REPO=${ONEBOX_REPO:-TheHSI-HQ/Deployable}
VERSION=${ONEBOX_VERSION:-latest}
PREFIX=${PREFIX:-/usr/local/bin}

case "$(uname -m)" in
  x86_64|amd64)  ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac
[ "$(uname -s)" = Linux ] || { echo "deployable supports Linux only" >&2; exit 1; }

if [ "$VERSION" = latest ]; then
  BASE="https://github.com/$REPO/releases/latest/download"
else
  BASE="https://github.com/$REPO/releases/download/$VERSION"
fi
FILE="deployable_linux_${ARCH}.tar.gz"

fetch() { if command -v curl >/dev/null; then curl -fsSL "$1" -o "$2"; else wget -qO "$2" "$1"; fi; }

TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
fetch "$BASE/$FILE" "$TMP/$FILE"
fetch "$BASE/checksums.txt" "$TMP/checksums.txt"

# Verify checksum before installing anything.
WANT=$(grep " $FILE\$" "$TMP/checksums.txt" | cut -d' ' -f1)
GOT=$(sha256sum "$TMP/$FILE" | cut -d' ' -f1)
[ -n "$WANT" ] && [ "$WANT" = "$GOT" ] || { echo "checksum mismatch for $FILE" >&2; exit 1; }

tar -xzf "$TMP/$FILE" -C "$TMP" deployable
install -m 0755 "$TMP/deployable" "$PREFIX/deployable"
echo "installed $("$PREFIX/deployable" version) to $PREFIX/deployable"
