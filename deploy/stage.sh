#!/usr/bin/env bash
set -euo pipefail
umask 077

deploy_dir=$(cd -- "$(dirname -- "$0")" && pwd)
repo=$(cd -- "$deploy_dir/.." && pwd)
# shellcheck disable=SC1091
source -- "$deploy_dir/lib.sh"

if [[ $# != 2 && $# != 3 ]]; then
  printf 'Usage: %s APPROVED_VMLINUX APPROVED_DERIVED_DIR [DEPLOY_ENV]\n' "$0" >&2
  exit 2
fi

kernel=$(realpath -- "$1")
derived=$(realpath -- "$2")
load_deploy_env "${3:-}"

[[ -r $derived/guest-rootfs.ext4 ]] || deploy_die "missing $derived/guest-rootfs.ext4"
[[ -r $derived/guest-boot-artifacts.json ]] || deploy_die "missing $derived/guest-boot-artifacts.json"
[[ -x $FIRECRACKER ]] || deploy_die "FIRECRACKER is not executable: $FIRECRACKER"
[[ -x $JAILER ]] || deploy_die "JAILER is not executable: $JAILER"

export GOTOOLCHAIN=local
go_version=$(go env GOVERSION)
[[ $go_version == "$GO_VERSION" ]] || deploy_die "stage requires $GO_VERSION on PATH; found $go_version"

"$deploy_dir/render.sh" "${3:-}"

mkdir -p -- "$STAGING_DIR"
cp -- "$kernel" "$STAGING_DIR/vmlinux"
cp --sparse=always -- "$derived/guest-rootfs.ext4" "$STAGING_DIR/guest-rootfs.ext4"
cp -- "$derived/guest-boot-artifacts.json" "$STAGING_DIR/guest-boot-artifacts.json"

cd -- "$STAGING_DIR"
if [[ -n $ARTIFACTS_SHA256 ]]; then
  sums=$(realpath -- "$ARTIFACTS_SHA256")
  [[ -r $sums ]] || deploy_die "ARTIFACTS_SHA256 is not readable: $sums"
  sha256sum --check --strict "$sums"
else
  {
    sha256sum vmlinux guest-rootfs.ext4 guest-boot-artifacts.json
    sha256sum "$FIRECRACKER" "$JAILER"
  } >artifacts.sha256
  sha256sum --check --strict artifacts.sha256
fi

cd -- "$repo"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$STAGING_DIR/runner" ./cmd/runner
cd -- "$STAGING_DIR"
sha256sum runner >runner.sha256
printf 'staged bundle at %s\n' "$STAGING_DIR"
