#!/usr/bin/env bash
# Install a specific, reviewed release; no sudo and no automatic updates.
set -euo pipefail

version="${1:-}"
mode="${2:-}"
if [[ $# -gt 2 || ( -n "$mode" && "$mode" != --only-newer ) ]]; then
    echo "Invalid installer arguments." >&2
    exit 2
fi
stable_pattern='^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$'
if [[ "$mode" == --only-newer && ! "$version" =~ $stable_pattern ]]; then
    echo "Automatic updates require a stable release." >&2
    exit 2
fi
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
for command in sha256sum tar mktemp flock; do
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
# Keep the lock file in place; deleting it would allow a second inode to be
# locked by a racing installer. The OS releases the lock on process exit.
exec 9>>"$dest/.gocode-install.lock"
flock -n 9 || { echo "Another GoCode installer is running; retry later." >&2; exit 1; }
if [[ "$mode" == --only-newer ]]; then
    installed="$dest/gocode"
    if [[ ! -f "$installed" || -L "$installed" ]]; then
        echo "No regular installed binary; reinstall manually." >&2
        exit 1
    fi
    current="$("$installed" --version)"
    identity_pattern='^gocode (v[^ ]+) \(commit [0-9a-f]{40}\)$'
    if [[ ! "$current" =~ $identity_pattern ]]; then
        echo "Cannot determine installed stable version; reinstall manually." >&2
        exit 1
    fi
    current="${BASH_REMATCH[1]}"
    if [[ ! "$current" =~ $stable_pattern ]]; then
        echo "Installed version is not stable; reinstall manually." >&2
        exit 1
    fi
    a=("${BASH_REMATCH[@]:1]")
    [[ "$version" =~ $stable_pattern ]]
    b=("${BASH_REMATCH[@]:1]")
    upgrade=false
    for i in 0 1 2; do
        if (( b[i] > a[i] )); then upgrade=true; break; fi
        if (( b[i] < a[i] )); then break; fi
    done
    if [[ "$upgrade" == false ]]; then
        echo "Already on $current (same or newer than $version)."
        exit 0
    fi
fi
mv -fT -- "$staged" "$dest/gocode"
staged=""
echo "Installed $identity to $dest/gocode"
case ":$PATH:" in
    *":$dest:"*) ;;
    *) printf 'Add this directory to your PATH (for your shell): %s\n' "$dest" ;;
esac
echo "Run: gocode --version"
