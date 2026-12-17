#!/usr/bin/env bash
# Copyright IBM Corp. 2017, 2026
# SPDX-License-Identifier: MPL-2.0

# Publish this provider to the doppel HCP Terraform private registry.
# Matches the 3.3.0 upload: four platform zips, each containing only
# terraform-provider-helm_v<version>, plus a binary GPG-signed SHA256SUMS.
#
# Required environment:
#   TFC_API_TOKEN     HCP Terraform token that can manage private providers
#   GPG_PRIVATE_KEY   ASCII-armored secret key for GPG_KEY_ID
# Optional environment:
#   GPG_PASSPHRASE    passphrase for that key; empty when the key has none
#   GPG_KEY_ID        defaults to the key registered for this machine's uploader

set -euo pipefail

TFC_API="${TFC_API:-https://app.terraform.io/api/v2}"
TFC_ORGANIZATION="${TFC_ORGANIZATION:-doppel}"
TFC_NAMESPACE="${TFC_NAMESPACE:-doppel}"
PROVIDER_NAME="${PROVIDER_NAME:-helm}"
GPG_KEY_ID="${GPG_KEY_ID:-BA0CEFEAFB60F16A}"
GPG_PASSPHRASE="${GPG_PASSPHRASE:-}"

: "${TFC_API_TOKEN:?TFC_API_TOKEN is required}"
: "${GPG_PRIVATE_KEY:?GPG_PRIVATE_KEY is required}"

for cmd in curl jq gpg zip go sha256sum; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "missing required command: $cmd" >&2
    exit 1
  fi
done

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

if [ "${GITHUB_ACTIONS:-}" = "true" ] && [ "${GITHUB_REF:-}" != "refs/heads/main" ]; then
  echo "Refusing to publish from ${GITHUB_REF}. Run this workflow on main." >&2
  exit 1
fi

VERSION=$(tr -d '[:space:]' < version/VERSION)
if ! [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "version/VERSION must be plain MAJOR.MINOR.PATCH, got: ${VERSION}" >&2
  exit 1
fi

provider_base="terraform-provider-${PROVIDER_NAME}"
version_path="/organizations/${TFC_ORGANIZATION}/registry-providers/private/${TFC_NAMESPACE}/${PROVIDER_NAME}/versions/${VERSION}"
created_version=0
dist=$(mktemp -d)
gpg_home=$(mktemp -d)
chmod 700 "$gpg_home"
export GNUPGHOME="$gpg_home"

cleanup() {
  local status=$?
  if [ "$created_version" -eq 1 ] && [ "$status" -ne 0 ]; then
    echo "Publish failed after creating ${VERSION}. Deleting the incomplete version so it can be retried." >&2
    api DELETE "$version_path" >/dev/null ||
      echo "Could not delete ${VERSION}. Delete it in HCP Terraform before retrying." >&2
  fi
  rm -rf "$dist" "$gpg_home"
}
trap cleanup EXIT

api() {
  local method=$1
  local path=$2
  local body=${3:-}
  local tmp code
  tmp=$(mktemp)
  if [ -n "$body" ]; then
    code=$(curl -sS -o "$tmp" -w '%{http_code}' \
      -X "$method" \
      -H "Authorization: Bearer ${TFC_API_TOKEN}" \
      -H "Content-Type: application/vnd.api+json" \
      --data "$body" \
      "${TFC_API}${path}") || {
      rm -f "$tmp"
      return 1
    }
  else
    code=$(curl -sS -o "$tmp" -w '%{http_code}' \
      -X "$method" \
      -H "Authorization: Bearer ${TFC_API_TOKEN}" \
      -H "Content-Type: application/vnd.api+json" \
      "${TFC_API}${path}") || {
      rm -f "$tmp"
      return 1
    }
  fi
  if [ "$code" -lt 200 ] || [ "$code" -ge 300 ]; then
    echo "HCP Terraform API ${method} ${path} returned ${code}" >&2
    cat "$tmp" >&2
    rm -f "$tmp"
    return 1
  fi
  cat "$tmp"
  rm -f "$tmp"
}

upload() {
  local file=$1
  local url=$2
  local tmp code
  tmp=$(mktemp)
  code=$(curl -sS -o "$tmp" -w '%{http_code}' \
    -X PUT \
    -H "Content-Type: application/octet-stream" \
    --data-binary @"$file" \
    "$url") || {
    rm -f "$tmp"
    return 1
  }
  if [ "$code" -lt 200 ] || [ "$code" -ge 300 ]; then
    echo "Upload of $(basename "$file") failed with HTTP ${code}" >&2
    cat "$tmp" >&2
    rm -f "$tmp"
    return 1
  fi
  rm -f "$tmp"
}

lookup_code=$(curl -sS -o /dev/null -w '%{http_code}' \
  -H "Authorization: Bearer ${TFC_API_TOKEN}" \
  -H "Content-Type: application/vnd.api+json" \
  "${TFC_API}${version_path}") || exit 1
if [ "$lookup_code" = "200" ]; then
  echo "${TFC_NAMESPACE}/${PROVIDER_NAME} ${VERSION} is already in the private registry." >&2
  exit 1
fi
if [ "$lookup_code" != "404" ]; then
  echo "Looking up ${VERSION} returned HTTP ${lookup_code}." >&2
  exit 1
fi

platforms=(
  "linux amd64"
  "linux arm64"
  "darwin amd64"
  "darwin arm64"
)

echo "Building ${provider_base} ${VERSION}"
for pair in "${platforms[@]}"; do
  os=${pair%% *}
  arch=${pair##* }
  bin_name="${provider_base}_v${VERSION}"
  zip_name="${provider_base}_${VERSION}_${os}_${arch}.zip"
  echo "  ${os}/${arch}"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
    -o "${dist}/${bin_name}" \
    -trimpath \
    -buildvcs=false \
    -ldflags "-s -w -X main.Version=${VERSION}" \
    .
  (
    cd "$dist"
    zip -q -X "$zip_name" "$bin_name"
  )
  rm -f "${dist}/${bin_name}"
done

sums_name="${provider_base}_${VERSION}_SHA256SUMS"
(
  cd "$dist"
  # sha256sum writes "<hash><two spaces><filename>". Sort by filename.
  sha256sum "${provider_base}_${VERSION}_"*.zip | sort -k2 > "$sums_name"
)
sums="${dist}/${sums_name}"
if [ "$(wc -l < "$sums" | tr -d '[:space:]')" -ne "${#platforms[@]}" ]; then
  echo "Expected ${#platforms[@]} checksum lines" >&2
  exit 1
fi
if grep -qvE "^[0-9a-f]{64}  ${provider_base}_${VERSION}_.+\.zip$" "$sums"; then
  echo "SHA256SUMS is not in the registry's expected format:" >&2
  cat "$sums" >&2
  exit 1
fi

printf '%s\n' "$GPG_PRIVATE_KEY" | gpg --batch --import >/dev/null
gpg --batch --yes --pinentry-mode loopback \
  --passphrase-fd 3 \
  --local-user "$GPG_KEY_ID" \
  --detach-sign \
  "$sums" 3<<<"$GPG_PASSPHRASE"
sig="${sums}.sig"

verify_status=$(gpg --status-fd 1 --verify "$sig" "$sums" 2>&1 || true)
fingerprint=$(printf '%s\n' "$verify_status" | awk '/^\[GNUPG:\] VALIDSIG / {print $3; exit}')
signed_by=$(printf '%s' "$fingerprint" | awk '{print toupper(substr($0, length($0)-15, 16))}')
want_key=$(printf '%s' "$GPG_KEY_ID" | tr '[:lower:]' '[:upper:]')
if [ -z "$signed_by" ] || [ "$signed_by" != "$want_key" ]; then
  echo "Signature key ${signed_by:-<none>} does not match registered key ${want_key}." >&2
  printf '%s\n' "$verify_status" >&2
  exit 1
fi

create_body=$(jq -n \
  --arg version "$VERSION" \
  --arg key_id "$want_key" \
  '{data:{type:"registry-provider-versions", attributes:{version:$version, "key-id":$key_id, protocols:["6.0"]}}}')
create_resp=$(api POST "/organizations/${TFC_ORGANIZATION}/registry-providers/private/${TFC_NAMESPACE}/${PROVIDER_NAME}/versions" "$create_body")
created_version=1

shasums_url=$(printf '%s' "$create_resp" | jq -er '.data.links["shasums-upload"]')
shasums_sig_url=$(printf '%s' "$create_resp" | jq -er '.data.links["shasums-sig-upload"]')
upload "$sums" "$shasums_url"
upload "$sig" "$shasums_sig_url"

for pair in "${platforms[@]}"; do
  os=${pair%% *}
  arch=${pair##* }
  zip_name="${provider_base}_${VERSION}_${os}_${arch}.zip"
  zip_shasum=$(awk -v file="$zip_name" '$2 == file {print $1}' "$sums")
  if [ -z "$zip_shasum" ]; then
    echo "No checksum for ${zip_name}" >&2
    exit 1
  fi
  platform_body=$(jq -n \
    --arg os "$os" \
    --arg arch "$arch" \
    --arg shasum "$zip_shasum" \
    --arg filename "$zip_name" \
    '{data:{type:"registry-provider-platforms", attributes:{os:$os, arch:$arch, shasum:$shasum, filename:$filename}}}')
  platform_resp=$(api POST "${version_path}/platforms" "$platform_body")
  binary_url=$(printf '%s' "$platform_resp" | jq -er '.data.links["provider-binary-upload"]')
  upload "${dist}/${zip_name}" "$binary_url"
  echo "  uploaded ${zip_name}"
done

echo "Published app.terraform.io/${TFC_NAMESPACE}/${PROVIDER_NAME} ${VERSION}"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  {
    echo "### Published ${TFC_NAMESPACE}/${PROVIDER_NAME} ${VERSION}"
    echo
    echo "Source: \`app.terraform.io/${TFC_NAMESPACE}/${PROVIDER_NAME}\`"
    echo
    echo "Platforms: linux_amd64, linux_arm64, darwin_amd64, darwin_arm64"
  } >> "$GITHUB_STEP_SUMMARY"
fi
