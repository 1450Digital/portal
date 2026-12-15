#!/bin/sh
# Portal installer: downloads the portal binary for this machine, checks it
# against the release's SHA256SUMS, and installs it. Any arguments are passed
# to `portal join`, so a new machine can go from nothing to paired in one line:
#
#   curl -fsSL <url>/install.sh | sh -s -- --relay https://relay.example.com --inject-only
#
# Environment:
#   PORTAL_DOWNLOAD_URL  where binaries and SHA256SUMS live
#                        (default: the latest GitHub release)
#   PORTAL_INSTALL_DIR   where to put the binary (default: ~/.local/bin,
#                        or /usr/local/bin when run as root)
#
# The checksum guards against corrupt or truncated downloads. It comes from
# the same place as the binary, so on its own it does not protect against a
# compromised release host: check the binary against the signed release.json
# if that matters to you. Once installed, `portal update` and the daemon only
# install releases signed with Portal's release key.
set -eu

BASE="${PORTAL_DOWNLOAD_URL:-https://github.com/1450Digital/portal/releases/latest/download}"

say() { printf '%s\n' "$*" >&2; }
die() { say "portal install: $*"; exit 1; }

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported OS $(uname -s) (Linux and macOS only)" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) die "unsupported CPU $(uname -m) (amd64 and arm64 only)" ;;
esac
name="portal_${os}_${arch}"

if [ -n "${PORTAL_INSTALL_DIR:-}" ]; then
  dir="$PORTAL_INSTALL_DIR"
elif [ "$(id -u)" = 0 ]; then
  dir=/usr/local/bin
else
  dir="$HOME/.local/bin"
fi

if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL --proto '=https,http' -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q -O "$2" "$1"; }
else
  die "need curl or wget"
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  die "need sha256sum or shasum to verify the download"
fi

tmp="$(mktemp -d)"
# Remove only what this script downloads, then the (now empty) directory.
cleanup() { rm -f "$tmp/portal" "$tmp/SHA256SUMS"; rmdir "$tmp" 2>/dev/null || true; }
trap cleanup EXIT
trap 'cleanup; exit 130' INT TERM

say "Downloading ${name}…"
fetch "$BASE/$name" "$tmp/portal" || die "download failed: $BASE/$name"
fetch "$BASE/SHA256SUMS" "$tmp/SHA256SUMS" || die "download failed: $BASE/SHA256SUMS"

want="$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1; exit }' "$tmp/SHA256SUMS")"
[ -n "$want" ] || die "SHA256SUMS has no entry for $name"
got="$(sha256 "$tmp/portal")"
[ "$got" = "$want" ] || die "checksum mismatch for $name (expected $want, got $got); not installing"

mkdir -p "$dir"
chmod 0755 "$tmp/portal"
mv -f "$tmp/portal" "$dir/portal"
say "Installed $("$dir/portal" version 2>/dev/null || echo portal) to $dir/portal"

case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "Note: $dir is not on your PATH. Add it, or run $dir/portal directly." ;;
esac

if [ "$#" -gt 0 ]; then
  say ""
  # A machine set up from this script is usually a server or agent box: it
  # receives, and keeps its own edits until `portal push`. Pass --source for
  # one that should send its edits on its own, like a laptop.
  case " $* " in
    *" --source "*|*" --follower "*) ;;
    *) set -- "$@" --follower ;;
  esac
  exec "$dir/portal" join "$@"
fi

say ""
say "Next:"
say "  another machine of yours:  portal join --relay <your relay>     (then approve it on a machine you have)"
say "  a teammate's invite:       portal team accept <code> --relay <their relay>"
say "  your first machine:        PORTAL_REGISTRATION_TOKEN=<token> portal login --relay <relay>"
say "Then, so it syncs in the background:  portal daemon install"
