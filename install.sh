#!/bin/sh
# Install alm from the latest GitHub release (macOS, Linux, FreeBSD).
#   curl -fsSL https://raw.githubusercontent.com/phuzle/alm/main/install.sh | sh
# Options (env): ALM_VERSION=v0.1.0  ALM_INSTALL_DIR=~/.local/bin
set -eu

REPO=phuzle/alm
DIR=${ALM_INSTALL_DIR:-$HOME/.local/bin}

case $(uname -s) in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  FreeBSD) os=freebsd ;;
  *) echo "alm: unsupported OS $(uname -s) (on Windows use install.ps1 or scoop)" >&2; exit 1 ;;
esac
case $(uname -m) in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "alm: unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

if [ -n "${ALM_VERSION:-}" ]; then
  base="https://github.com/$REPO/releases/download/$ALM_VERSION"
else
  base="https://github.com/$REPO/releases/latest/download"
fi
file="alm_${os}_${arch}.tar.gz"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "downloading $file..."
curl -fsSL "$base/$file" -o "$tmp/$file"
curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt"

want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/checksums.txt")
if command -v sha256sum >/dev/null; then
  got=$(sha256sum "$tmp/$file" | awk '{ print $1 }')
else
  got=$(shasum -a 256 "$tmp/$file" | awk '{ print $1 }')
fi
[ -n "$want" ] && [ "$want" = "$got" ] || { echo "alm: checksum mismatch for $file" >&2; exit 1; }

tar -xzf "$tmp/$file" -C "$tmp" alm
mkdir -p "$DIR"
install -m 0755 "$tmp/alm" "$DIR/alm"
echo "installed $("$DIR/alm" --version) to $DIR/alm"

case ":$PATH:" in
  *":$DIR:"*) ;;
  *) echo "note: $DIR is not on your PATH" ;;
esac

shell=$(basename "${SHELL:-sh}")
case $shell in
  zsh) rc='~/.zshrc'; line='eval "$(alm init zsh)"' ;;
  bash) rc='~/.bashrc'; line='eval "$(alm init bash)"' ;;
  fish) rc='~/.config/fish/config.fish'; line='alm init fish | source' ;;
  *) rc='your shell rc'; line='eval "$(alm init <shell>)"' ;;
esac
echo
echo "next: add this line to $rc and restart your shell:"
echo "  $line"
