#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ $# != 3 ]]; then
  echo "Usage: $0 APPROVED_VMLINUX APPROVED_DERIVED_DIR NEW_STAGING_DIR" >&2
  exit 2
fi

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
kernel=$(realpath -- "$1")
derived=$(realpath -- "$2")
stage=$(realpath -m -- "$3")
vmm=/opt/ju-jail/firecracker/v1.17.0
export GOTOOLCHAIN=local
test "$(go env GOVERSION)" = go1.27.5

mkdir -- "$stage"
cp -- "$kernel" "$stage/vmlinux"
cp --sparse=always -- "$derived/guest-rootfs.ext4" "$stage/guest-rootfs.ext4"
cp -- "$derived/guest-boot-artifacts.json" "$stage/guest-boot-artifacts.json"
cp -- "$repo/deploy/"{supervisor.json,tunnel.json} "$repo/deploy/systemd/"* "$stage/"
cat > "$stage/approved.sha256" <<'SUMS'
1fd20d8cca2c2e332e42eb5594e5765f2d05bb960ad55235667d74b990b33942  vmlinux
7941a1099e2003087142ccc4a6f4cefce7277b47f3cbb0951717175306cb9d62  guest-rootfs.ext4
64a68ff923e4b4f41451448d37bacb6d62ff6d03460030b8153488248c3d148e  guest-boot-artifacts.json
99ad0f5cd0514a88aad0e9ae8cfdb3cc3b4ab9d190e1194602406c786b5de7a5  /opt/ju-jail/firecracker/v1.17.0/firecracker
65ef226e96f0ceda55ba643f445801ef2cc0ea667ef67cad8ac4f406c9c8434f  /opt/ju-jail/firecracker/v1.17.0/jailer
SUMS
cd -- "$stage"
sha256sum --check --strict approved.sha256
test -x "$vmm/firecracker"
test -x "$vmm/jailer"
cd -- "$repo"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$stage/runner" ./cmd/runner
cd -- "$stage"
sha256sum runner > runner.sha256
