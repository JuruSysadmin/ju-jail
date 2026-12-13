#!/usr/bin/env bash
set -euo pipefail
umask 077
scripts_dir=$(cd -- "$(dirname -- "$0")" && pwd)

: "${R2_TEMPLATES_BUCKET:?}"
: "${R2_ACCOUNT:?}"
: "${BUILD_ID:?}"
DEST="${DEST:-/var/lib/ju-jail/images}"
MIN_FREE_DISK_MIB="${MIN_FREE_DISK_MIB:-2048}"
PREFIX="templates/${BUILD_ID}"
ENDPOINT="https://${R2_ACCOUNT}.r2.cloudflarestorage.com"
artifacts=(vmlinux guest-rootfs.ext4 guest-boot-artifacts.json)

command -v aws >/dev/null || { echo "aws CLI required" >&2; exit 1; }
command -v python3 >/dev/null || { echo "Python 3.11+ required" >&2; exit 1; }
command -v sha256sum >/dev/null || { echo "sha256sum required" >&2; exit 1; }
command -v flock >/dev/null || { echo "flock required" >&2; exit 1; }
mkdir -p -- "$DEST"
exec {sync_lock}< "$DEST"
if ! flock -n "$sync_lock"; then
  printf 'another template sync is already using %s\n' "$DEST" >&2
  exit 1
fi

export AWS_DEFAULT_REGION=auto
if [[ ! $MIN_FREE_DISK_MIB =~ ^[1-9][0-9]{0,8}$ ]]; then
  printf 'MIN_FREE_DISK_MIB must be a positive integer in MiB\n' >&2
  exit 2
fi
required_bytes=$((MIN_FREE_DISK_MIB * 1024 * 1024))
for name in "${artifacts[@]}"; do
  size=$(aws --endpoint-url "$ENDPOINT" s3api head-object \
    --bucket "$R2_TEMPLATES_BUCKET" --key "${PREFIX}/${name}" \
    --query ContentLength --output text)
  if [[ ! $size =~ ^[1-9][0-9]{0,14}$ ]]; then
    printf 'invalid ContentLength for %s\n' "$name" >&2
    exit 1
  fi
  required_bytes=$((required_bytes + size))
done
available_bytes=$(df --output=avail --block-size=1 -- "$DEST" | awk 'NR == 2 {print $1}')
if [[ ! $available_bytes =~ ^(0|[1-9][0-9]{0,17})$ ]]; then
  printf 'cannot determine available disk space in %s\n' "$DEST" >&2
  exit 1
fi
if ((available_bytes < required_bytes)); then
  printf 'insufficient disk space in %s: %s bytes available, %s required including headroom\n' \
    "$DEST" "$available_bytes" "$required_bytes" >&2
  exit 1
fi

staging=$(mktemp -d -- "$DEST/.template-sync.XXXXXXXX")
trap 'rm -rf -- "$staging"' EXIT
for name in "${artifacts[@]}"; do
  aws --endpoint-url "$ENDPOINT" s3 cp \
    "s3://${R2_TEMPLATES_BUCKET}/${PREFIX}/${name}" "${staging}/${name}"
done
verify_options=()
if [[ -n ${EXPECTED_MANIFEST_SHA256:-} ]]; then
  verify_options+=(--manifest-sha256 "$EXPECTED_MANIFEST_SHA256")
fi
python3 "$scripts_dir/template-release.py" verify "$staging" "${verify_options[@]}" >/dev/null
for name in "${artifacts[@]}"; do
  mv -fT -- "${staging}/${name}" "${DEST}/${name}"
done

(
  cd -- "$DEST"
  sha256sum "${artifacts[@]}"
)
