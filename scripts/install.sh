#!/usr/bin/env bash
# Install a specific, reviewed release; no sudo and no automatic updates.
set -euo pipefail

version="${1:-}"
dest="${GOCODE_INSTALL_DIR:-$HOME/.local/bin}"
assets="${GOCODE_RELEASE_DIR:-}"
if [[ ! "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]]; then
    echo "Usage: bash install.sh v0.1.0" >&2
    exit 2
fi
if [[ "$(uname -s)" != Linux || "$(uname -m)" != x86_64 ]]; then
    echo "GoCode currently supports Linux amd64 only with this installer." >&2
    exit 2
fi
for command in sha256sum tar mktemp; do
    command -v "$command" >/dev/null || { echo "Missing $command" >&2; exit 2; }
done
work="$(mktemp -d)"
staged=""
trap 'rm -rf -- "$work"; if [[ -n "$staged" ]]; then rm -f -- "$staged"; fi' EXIT
name="gocode-$version-linux-amd64"
archive="$name.tar.gz"
if [[ -n "$assets" ]]; then
    cp -- "$assets/$archive" "$assets/$archive.sha256" "$work/"
else
    base="https://github.com/ckyong826/gocode/releases/download/$version"
    curl --fail --silent --show-error --location --connect-timeout 10 --max-time 120 --proto '=https' --proto-redir '=https' --output "$work/$archive" "$base/$archive"
    curl --fail --silent --show-error --location --connect-timeout 10 --max-time 120 --proto '=https' --proto-redir '=https' --output "$work/$archive.sha256" "$base/$archive.sha256"
fi
# Check the digest for exactly the expected filename; never follow arbitrary
# paths from a downloaded checksum file.
read -r expected filename extra < "$work/$archive.sha256"
actual="$(sha256sum "$work/$archive")"
if [[ ! "$expected" =~ ^[a-fA-F0-9]{64}$ || "$filename" != "$archive" || -n "$extra" || "${actual%% *}" != "${expected,,}" ]]; then
    echo "Release checksum mismatch; installation aborted." >&2
    exit 1
fi
mkdir -p -- "$dest"
staged="$(mktemp "$dest/.gocode-install.XXXXXX")"
# Extract only the binary bytes, never arbitrary archive paths.
tar -xOzf "$work/$archive" "$name/gocode" > "$staged"
chmod 755 "$staged"
identity="$("$staged" --version)"
if [[ "$identity" != "gocode $version (commit "* || "$identity" == *dirty* || "$identity" == *unknown* ]]; then
    echo "Unexpected binary version: $identity" >&2
    exit 1
fi
mv -fT -- "$staged" "$dest/gocode"
staged=""
echo "Installed $identity to $dest/gocode"
case ":$PATH:" in
    *":$dest:"*) ;;
    *) printf 'Add this directory to your PATH (for your shell): %s\n' "$dest" ;;
esac
echo "Run: gocode --version"
