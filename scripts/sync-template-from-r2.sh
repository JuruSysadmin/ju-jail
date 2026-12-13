#!/usr/bin/env bash
set -euo pipefail
umask 077

: "${R2_TEMPLATES_BUCKET:?}"
: "${R2_ACCOUNT:?}"
: "${BUILD_ID:?}"
DEST="${DEST:-/var/lib/ju-jail/images}"
PREFIX="templates/${BUILD_ID}"
ENDPOINT="https://${R2_ACCOUNT}.r2.cloudflarestorage.com"

command -v aws >/dev/null || { echo "aws CLI required" >&2; exit 1; }
command -v sha256sum >/dev/null || { echo "sha256sum required" >&2; exit 1; }
mkdir -p -- "$DEST"

export AWS_DEFAULT_REGION=auto
for name in vmlinux guest-rootfs.ext4 guest-boot-artifacts.json; do
  aws --endpoint-url "$ENDPOINT" s3 cp \
    "s3://${R2_TEMPLATES_BUCKET}/${PREFIX}/${name}" "${DEST}/${name}"
done

(
  cd -- "$DEST"
  sha256sum vmlinux guest-rootfs.ext4 guest-boot-artifacts.json
)
