#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 3 && $# != 4 ]]; then
  printf 'Usage: %s BASE.ext4 VMLINUX DERIVED_IMAGE_DIR [exec|files|network|stream|http|sdk|recovery|load]\n' "$0" >&2
  exit 2
fi

test_filter='^TestRealGuestAgent$'
package=./internal/sandbox
unit_options=()
sdk_node=
sdk_entry=
if [[ $# == 4 ]]; then
  case "$4" in
    exec) test_filter='^TestRealGuestExec$' ;;
    files) test_filter='^TestRealGuestFiles$' ;;
    network) test_filter='^TestRealGuestNetwork$' ;;
    stream) test_filter='^TestRealGuestStreaming$' ;;
    http|sdk|recovery|load)
      test_filter='^TestRealLocalAPI$'
      if [[ "$4" == recovery ]]; then test_filter='^TestRealLocalAPIRecovery$'; fi
      if [[ "$4" == load ]]; then test_filter='^TestRealLocalAPILoad$'; fi
      package=./internal/localapi
      unit_options+=(--property=PrivateNetwork=yes)
      ;;
    *) exit 2 ;;
  esac
fi

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
if [[ ${4:-} == sdk ]]; then
  sdk_node=$(realpath -- "$(type -P node)")
  sdk_entry="$repo/sdk/examples/smoke.mjs"
  if [[ ! -r $sdk_entry || ! -r $repo/sdk/dist/index.js ]]; then
    printf 'SDK smoke requires npm run build in sdk/.\n' >&2
    exit 1
  fi
fi
base=$(realpath -- "$1")
kernel=$(realpath -- "$2")
image=$(realpath -- "$3")
manifest="$repo/docs/first-boot-artifacts.json"
for artifact in "$base" "$kernel" "$image/guest-boot-artifacts.json" "$image/guest-rootfs.ext4"; do
  if [[ ! -r $artifact ]]; then
    printf 'Smoke requires a readable artifact: %s\n' "$artifact" >&2
    exit 1
  fi
done
if [[ ! -c /dev/kvm ]]; then
  printf 'Smoke requires /dev/kvm on the host.\n' >&2
  exit 1
fi
export GOTOOLCHAIN=local
go_version=$(go env GOVERSION)
if [[ $go_version != go1.27.5 ]]; then
  printf 'Smoke requires Go 1.27.5 on PATH with GOROOT unset; found %s.\n' "$go_version" >&2
  exit 1
fi
getent passwd 943
getent group 943

smoke_dir=$(mktemp -d "${TMPDIR:-/tmp}/jj-guest-smoke.XXXXXXXX")
trap 'if [ -f "$smoke_dir/sandbox.test" ]; then unlink "$smoke_dir/sandbox.test"; fi; rmdir "$smoke_dir"' EXIT
(
  cd -- "$repo"
  go test -c -tags=first_boot_integration -o "$smoke_dir/sandbox.test" "$package"
)
unit="ju-jail-guest-${smoke_dir##*.}.service"

sudo /usr/bin/systemd-run --unit="$unit" --slice=system.slice \
  --wait --pipe --collect --service-type=exec --expand-environment=no \
  --property='Delegate=cpu memory pids' --property=DelegateSubgroup=runner \
  "${unit_options[@]}" \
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
    if [[ "$7" == "^TestRealLocalAPI$" || "$7" == "^TestRealLocalAPIRecovery$" || "$7" == "^TestRealLocalAPILoad$" ]]; then
      export JU_JAIL_API_SMOKE=1 JU_JAIL_API_UID="$8" JU_JAIL_API_GID="$9"
    fi
    if [[ -n "${10}" ]]; then
      export JU_JAIL_SDK_NODE="${10}" JU_JAIL_SDK_SMOKE="${11}"
    fi
    if [[ "$7" == "^TestRealGuestNetwork$" ]]; then
      export JU_JAIL_NETWORK_SMOKE_ISOLATED=1
      exec /usr/bin/unshare --net --mount --propagation private -- "$2" -test.run "$7" -test.count=1 -test.v -test.timeout=5m
    fi
    test_options=()
    if [[ "$7" == "^TestRealLocalAPILoad$" ]]; then test_options+=(-test.parallel=16); fi
    exec "$2" -test.run "$7" -test.count=1 -test.v -test.timeout=5m "${test_options[@]}"
  ' bash "$unit" "$smoke_dir/sandbox.test" "$manifest" "$kernel" "$base" "$image" "$test_filter" "$(id -u)" "$(id -g)" "$sdk_node" "$sdk_entry"
