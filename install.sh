#!/usr/bin/env sh

set -eu

load_metadata_defaults() {
  case "${0##*/}" in
    sh|bash|dash|zsh|-)
      return 0
      ;;
  esac

  script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd 2>/dev/null || true)
  metadata_file="$script_dir/.koda.env"
  if [ -n "$script_dir" ] && [ -r "$metadata_file" ]; then
    # shellcheck disable=SC1090
    . "$metadata_file"
  fi
}

load_metadata_defaults

default_repo="${KODA_REPOSITORY_OWNER:-raoxiaoyan}/${KODA_REPOSITORY_NAME:-koda}"

REPO="${KODA_INSTALL_REPO:-$default_repo}"
VERSION="${KODA_VERSION:-latest}"
BIN_DIR="${KODA_INSTALL_BIN_DIR:-$HOME/.local/bin}"
BASE_URL="${KODA_INSTALL_BASE_URL:-}"

checksum_cmd() {
  if command -v sha256sum >/dev/null 2>&1; then
    echo "sha256sum"
    return 0
  fi

  if command -v shasum >/dev/null 2>&1; then
    echo "shasum -a 256"
    return 0
  fi

  echo "missing checksum tool: need sha256sum or shasum" >&2
  exit 1
}

checksum_file() {
  cmd=$(checksum_cmd)
  case "$cmd" in
    "sha256sum")
      sha256sum "$1" | awk '{print $1}'
      ;;
    *)
      shasum -a 256 "$1" | awk '{print $1}'
      ;;
  esac
}

os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)

case "$os" in
  darwin|linux)
    ;;
  *)
    echo "unsupported operating system: $os" >&2
    exit 1
    ;;
esac

case "$arch" in
  x86_64|amd64)
    arch="amd64"
    ;;
  arm64|aarch64)
    arch="arm64"
    ;;
  *)
    echo "unsupported architecture: $arch" >&2
    exit 1
    ;;
esac

asset="koda_${os}_${arch}.tar.gz"

if [ "$VERSION" = "latest" ]; then
  release_path="latest/download"
else
  case "$VERSION" in
    v*)
      tag="$VERSION"
      ;;
    *)
      tag="v$VERSION"
      ;;
  esac
  release_path="download/${tag}"
fi

if [ -n "$BASE_URL" ]; then
  release_root="${BASE_URL%/}"
else
  release_root="https://github.com/${REPO}/releases/${release_path}"
fi

url="${release_root}/${asset}"
checksums_url="${release_root}/checksums.txt"

tmpdir=$(mktemp -d)
cleanup() {
  rm -rf "$tmpdir"
}
trap cleanup EXIT INT TERM

mkdir -p "$BIN_DIR"

archive_path="$tmpdir/$asset"
checksums_path="$tmpdir/checksums.txt"

curl -fsSL "$url" -o "$archive_path"
curl -fsSL "$checksums_url" -o "$checksums_path"

expected_checksum=$(awk -v asset="$asset" '$2 == asset { print $1 }' "$checksums_path")
if [ -z "$expected_checksum" ]; then
  echo "checksum entry not found for $asset" >&2
  exit 1
fi

actual_checksum=$(checksum_file "$archive_path")
if [ "$expected_checksum" != "$actual_checksum" ]; then
  echo "checksum mismatch for $asset" >&2
  echo "expected: $expected_checksum" >&2
  echo "actual:   $actual_checksum" >&2
  exit 1
fi

tar -xzf "$archive_path" -C "$tmpdir"

install_path="$BIN_DIR/koda"
mv "$tmpdir/koda" "$install_path"
chmod +x "$install_path"

echo "Installed koda to $install_path"
echo "Verified SHA-256 checksum for $asset"

case ":$PATH:" in
  *":$BIN_DIR:"*)
    ;;
  *)
    echo "Add $BIN_DIR to your PATH to run 'koda' from any directory."
    ;;
esac
