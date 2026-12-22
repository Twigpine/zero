#!/usr/bin/env bash
set -euo pipefail

ZERO_REPO="${ZERO_REPO:-Twigpine/zero}"
ZERO_VERSION="${ZERO_VERSION:-latest}"
ZERO_INSTALL_DIR="${ZERO_INSTALL_DIR:-$HOME/.local/bin}"
ZERO_GITHUB_API="${ZERO_GITHUB_API:-https://api.github.com}"
ZERO_GITHUB_BASE_URL="${ZERO_GITHUB_BASE_URL:-https://github.com}"

usage() {
  cat <<'EOF'
Install Zero from GitHub Releases.

Usage:
  scripts/install.sh [--version <version>] [--repo <owner/repo>] [--install-dir <path>]

Environment:
  ZERO_VERSION          Release version or tag. Defaults to latest.
  ZERO_REPO             GitHub repository. Defaults to Twigpine/zero.
  ZERO_INSTALL_DIR      Directory for the zero binary. Defaults to ~/.local/bin.
  ZERO_GITHUB_API       HTTPS API base URL. Defaults to https://api.github.com.
  ZERO_GITHUB_BASE_URL  HTTPS web base URL. Defaults to https://github.com.

Downloads require curl 7.21.0+ or GNU Wget 1.16+ for HTTPS redirect controls.
EOF
}

fail() {
  echo "zero install: $*" >&2
  exit 1
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --version)
      [ "$#" -ge 2 ] || fail "--version requires a value"
      ZERO_VERSION="$2"
      shift 2
      ;;
    --repo)
      [ "$#" -ge 2 ] || fail "--repo requires a value"
      ZERO_REPO="$2"
      shift 2
      ;;
    --install-dir)
      [ "$#" -ge 2 ] || fail "--install-dir requires a value"
      ZERO_INSTALL_DIR="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      fail "unknown argument: $1"
      ;;
  esac
done

need_command() {
  command -v "$1" >/dev/null 2>&1 || fail "$1 is required"
}

require_https_base() {
  local pattern='^https://[^/?#@[:space:]\\]+(/[^?#[:space:]\\]*)?$'
  [[ "$2" =~ $pattern ]] || fail "$1 must be an HTTPS base URL without credentials, query or fragment"
}

# Resolve a Location value against the HTTPS URL that returned it. A value with
# a scheme of its own must be HTTPS too. Wget folds any dot segments itself, but
# a base that ends in ".." is a directory, so the next hop goes inside it.
resolve_https_redirect() {
  local base="${1%%[?#]*}" location="$2" scheme='^[A-Za-z][A-Za-z0-9+.-]*:' authority
  authority="${base#https://}"
  authority="${authority%%/*}"
  case "$location" in
    https://*) echo "$location" ;;
    //*) echo "https:$location" ;;
    /*) echo "https://$authority$location" ;;
    \?*) echo "$base$location" ;;
    *)
      [[ ! "$location" =~ $scheme ]] || fail "refusing non-HTTPS redirect"
      case "$base" in "https://$authority" | */..) base="$base/" ;; esac
      echo "${base%/*}/$location"
      ;;
  esac
}

# Wget's --https-only covers recursive retrieval. Disable automatic redirects
# and check each Location before sending the next request.
wget_https() {
  local url="$1" output="$2" headers location hop
  shift 2
  for ((hop=0; hop<10; hop++)); do
    if headers="$(LC_ALL=C wget --no-config --max-redirect=0 --server-response \
        "$@" --output-document "$output" -- "$url" 2>&1)"; then
      return 0
    fi
    location="$(printf '%s\n' "$headers" | sed -n 's/^[[:space:]]*[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:[[:space:]]*\([^[:space:]]*\).*/\1/p' | head -n 1)"
    [ -n "$location" ] || fail "HTTPS download failed"
    url="$(resolve_https_redirect "$url" "$location")" || exit 1
  done
  fail "too many HTTPS redirects"
}

download() {
  local url="$1" output="$2"
  shift 2
  if [ "$downloader" = curl ]; then
    curl --disable --fail --location --show-error --silent --globoff \
      --proto '=https' --proto-redir '=https' "$@" --output "$output" -- "$url"
  else
    wget_https "$url" "$output" "$@"
  fi
}

detect_platform() {
  case "$(uname -s)" in
    Linux) echo "linux" ;;
    Darwin) echo "macos" ;;
    *) fail "unsupported platform: $(uname -s)" ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "x64" ;;
    arm64|aarch64) echo "arm64" ;;
    *) fail "unsupported architecture: $(uname -m)" ;;
  esac
}

latest_tag() {
  local metadata_file="$1"
  local api_url="${ZERO_GITHUB_API%/}/repos/${ZERO_REPO}/releases/latest"
  local tag

  download "$api_url" "$metadata_file" --header 'Accept: application/vnd.github+json' || fail "could not download release metadata"
  tag="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$metadata_file" | head -n 1)"
  [ -n "$tag" ] || fail "could not read tag_name from $api_url"
  echo "$tag"
}

verify_checksum() {
  local checksum_file="$1"

  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 -c "$checksum_file"
  elif command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c "$checksum_file"
  else
    fail "shasum or sha256sum is required"
  fi
}

find_extracted_entry() {
  local root="$1"
  local name="$2"
  local kind="$3"
  local candidate

  if [ "$kind" = "dir" ] && [ -d "$root/$name" ]; then
    echo "$root/$name"
    return 0
  fi
  if [ "$kind" = "file" ] && [ -f "$root/$name" ]; then
    echo "$root/$name"
    return 0
  fi

  for candidate in "$root"/*/"$name"; do
    if [ "$kind" = "dir" ] && [ -d "$candidate" ]; then
      echo "$candidate"
      return 0
    fi
    if [ "$kind" = "file" ] && [ -f "$candidate" ]; then
      echo "$candidate"
      return 0
    fi
  done

  return 1
}

find_extracted_binary() {
  find_extracted_entry "$1" "zero" "file"
}

copy_optional_file() {
  local name="$1"
  local source_path

  if source_path="$(find_extracted_entry "$extract_dir" "$name" "file")"; then
    cp "$source_path" "$ZERO_INSTALL_DIR/$name"
    chmod 755 "$ZERO_INSTALL_DIR/$name"
  fi
}

copy_optional_dir() {
  local name="$1"
  local source_path

  if source_path="$(find_extracted_entry "$extract_dir" "$name" "dir")"; then
    rm -rf "$ZERO_INSTALL_DIR/$name"
    cp -R "$source_path" "$ZERO_INSTALL_DIR/$name"
  fi
}

require_https_base ZERO_GITHUB_API "$ZERO_GITHUB_API"
require_https_base ZERO_GITHUB_BASE_URL "$ZERO_GITHUB_BASE_URL"
# curl added --proto and --proto-redir in 7.21.0. GNU Wget added
# --max-redirect in 1.11 and --no-config in 1.16.
if command -v curl >/dev/null 2>&1 && curl --disable --proto '=https' --proto-redir '=https' --version >/dev/null 2>&1; then
  downloader=curl
elif command -v wget >/dev/null 2>&1 && wget --no-config --max-redirect=0 --version >/dev/null 2>&1; then
  downloader=wget
else
  fail "HTTPS downloads require curl 7.21.0+ or GNU Wget 1.16+"
fi

need_command uname
need_command sed
need_command tar
need_command mktemp

tmp_dir="$(mktemp -d "${TMPDIR:-/tmp}/zero-install.XXXXXX")"
cleanup() {
  rm -rf "$tmp_dir"
}
trap cleanup EXIT

if [ "$ZERO_VERSION" = "latest" ]; then
  tag="$(latest_tag "$tmp_dir/latest.json")"
else
  case "$ZERO_VERSION" in
    v*) tag="$ZERO_VERSION" ;;
    *) tag="v$ZERO_VERSION" ;;
  esac
fi

version="${tag#v}"
platform="$(detect_platform)"
arch="$(detect_arch)"
archive_name="zero-v${version}-${platform}-${arch}.tar.gz"
checksum_name="${archive_name}.sha256"
release_url="${ZERO_GITHUB_BASE_URL%/}/${ZERO_REPO}/releases/download/${tag}"
archive_path="$tmp_dir/$archive_name"
checksum_path="$tmp_dir/$checksum_name"
extract_dir="$tmp_dir/extract"

echo "Installing Zero ${tag} for ${platform}-${arch}"
download "${release_url}/${archive_name}" "$archive_path"
download "${release_url}/${checksum_name}" "$checksum_path"

(
  cd "$tmp_dir"
  verify_checksum "$checksum_name"
)

mkdir -p "$extract_dir"
tar -xzf "$archive_path" -C "$extract_dir"

binary_path="$(find_extracted_binary "$extract_dir")" || fail "release archive did not contain zero"

mkdir -p "$ZERO_INSTALL_DIR"
cp "$binary_path" "$ZERO_INSTALL_DIR/zero"
chmod 755 "$ZERO_INSTALL_DIR/zero"
copy_optional_file "zero-linux-sandbox"
copy_optional_file "zero-seccomp"
copy_optional_dir "helpers"

echo "Installed $ZERO_INSTALL_DIR/zero"

case ":$PATH:" in
  *":$ZERO_INSTALL_DIR:"*) ;;
  *) echo "Add $ZERO_INSTALL_DIR to PATH to run zero from any directory." ;;
esac
