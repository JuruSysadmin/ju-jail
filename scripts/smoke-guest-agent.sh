#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 3 ]]; then
  printf 'Usage: %s BASE.ext4 VMLINUX DERIVED_IMAGE_DIR\n' "$0" >&2
  exit 2
fi

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
base=$(realpath -- "$1")
kernel=$(realpath -- "$2")
image=$(realpath -- "$3")
manifest="$repo/docs/first-boot-artifacts.json"
test -r "$base"
test -r "$kernel"
test -r "$image/guest-boot-artifacts.json"
test -r "$image/guest-rootfs.ext4"
test -c /dev/kvm
export GOTOOLCHAIN=local
test "$(go env GOVERSION)" = go1.27.5
getent passwd 943
getent group 943

smoke_dir=$(mktemp -d /tmp/jj-guest-smoke.XXXXXXXX)
trap 'if [ -f "$smoke_dir/sandbox.test" ]; then unlink "$smoke_dir/sandbox.test"; fi; rmdir "$smoke_dir"' EXIT
(
  cd -- "$repo"
  go test -c -tags=first_boot_integration -o "$smoke_dir/sandbox.test" ./internal/sandbox
)
unit="ju-jail-guest-${smoke_dir##*.}.service"

sudo /usr/bin/systemd-run --unit="$unit" --slice=system.slice \
  --wait --pipe --collect --service-type=exec --expand-environment=no \
  --property='Delegate=cpu memory pids' --property=DelegateSubgroup=runner \
  -- /usr/bin/bash -euc '
    test "$(/usr/bin/cat /proc/self/cgroup)" = "0::/system.slice/$1/runner"
    test "$(/usr/bin/systemctl show --value -p Delegate "$1")" = yes
    root="/sys/fs/cgroup/system.slice/$1"
    printf "+cpu +memory +pids\n" > "$root/cgroup.subtree_control"
    export JU_JAIL_BOOT_CGROUP_ROOT="$root" JU_JAIL_BOOT_WORK_PARENT=/var/lib
    export JU_JAIL_SMOKE_UID=943 JU_JAIL_SMOKE_GID=943
    export JU_JAIL_SMOKE_JAILER=/opt/ju-jail/firecracker/v1.17.0/jailer
    export JU_JAIL_SMOKE_FIRECRACKER=/opt/ju-jail/firecracker/v1.17.0/firecracker
    export JU_JAIL_BOOT_MANIFEST="$3" JU_JAIL_BOOT_KERNEL="$4" JU_JAIL_BOOT_ROOTFS="$5"
    export JU_JAIL_AGENT_MANIFEST="$6/guest-boot-artifacts.json" JU_JAIL_AGENT_ROOTFS="$6/guest-rootfs.ext4"
    exec "$2" -test.run "^TestRealGuestAgent$" -test.count=1 -test.v
  ' bash "$unit" "$smoke_dir/sandbox.test" "$manifest" "$kernel" "$base" "$image"
