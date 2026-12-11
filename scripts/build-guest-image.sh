#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 2 ]]; then
  printf 'Usage: %s BASE.ext4 NEW_OUTPUT_DIR\n' "$0" >&2
  exit 2
fi

repo=$(cd -- "$(dirname -- "$0")/.." && pwd)
base=$(realpath -- "$1")
output=$(realpath -m -- "$2")
manifest="$repo/docs/first-boot-artifacts.json"
epoch=1796787322

export GOTOOLCHAIN=local LC_ALL=C TZ=UTC
test "$(go env GOVERSION)" = go1.27.5
base_hash=$(jq -er '.artifacts[] | select(.role == "ubuntu_boot_ext4") | .sha256' "$manifest")
printf '%s  %s\n' "$base_hash" "$base" | sha256sum --check --strict
mkdir -m 700 -- "$output"
(
  cd -- "$repo"
  GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=0 \
    go build -mod=readonly -trimpath -buildvcs=false -o "$output/guest-agent" ./cmd/guest-agent
)
cd -- "$output"
cp --reflink=auto --sparse=always -- "$base" guest-rootfs.ext4
cp -- "$repo/scripts/ju-jail-guest-agent.service" agent.service
export SOURCE_DATE_EPOCH=$epoch E2FSPROGS_FAKE_TIME=$epoch

# debugfs edits only the private copy. Set mode, ownership and all timestamps
# of injected inodes, since the source files are owned by the build operator.
cat > image.debugfs <<'COMMANDS'
write guest-agent /usr/local/bin/ju-jail-guest-agent
write agent.service /etc/systemd/system/ju-jail-guest-agent.service
symlink /etc/systemd/system/multi-user.target.wants/ju-jail-guest-agent.service ../ju-jail-guest-agent.service
rm /etc/resolv.conf
symlink /etc/resolv.conf /proc/net/pnp
COMMANDS
for inode in /usr/local/bin/ju-jail-guest-agent \
             /etc/systemd/system/ju-jail-guest-agent.service \
             /etc/systemd/system/multi-user.target.wants/ju-jail-guest-agent.service \
             /etc/resolv.conf; do
  for field in atime mtime ctime crtime; do
    printf 'set_inode_field %s %s @%s\n' "$inode" "$field" "$epoch" >> image.debugfs
  done
  printf 'set_inode_field %s uid 0\nset_inode_field %s gid 0\n' "$inode" "$inode" >> image.debugfs
done
cat >> image.debugfs <<'COMMANDS'
set_inode_field /usr/local/bin/ju-jail-guest-agent mode 0100755
set_inode_field /etc/systemd/system/ju-jail-guest-agent.service mode 0100644
dump /usr/local/bin/ju-jail-guest-agent installed-agent
dump /etc/systemd/system/ju-jail-guest-agent.service installed.service
COMMANDS
debugfs -w -f image.debugfs guest-rootfs.ext4 > debugfs.log 2>&1
cmp -- guest-agent installed-agent
cmp -- agent.service installed.service
check_inode() {
  local stat_info
  stat_info=$(debugfs -R "stat $1" guest-rootfs.ext4)
  grep -Eq "Mode: +$2([[:space:]]|$)" <<< "$stat_info"
  grep -Eq 'User: +0 +Group: +0([[:space:]]|$)' <<< "$stat_info"
}
check_inode /usr/local/bin/ju-jail-guest-agent 0755
check_inode /etc/systemd/system/ju-jail-guest-agent.service 0644
check_inode /etc/systemd/system/multi-user.target.wants/ju-jail-guest-agent.service 0777
check_inode /etc/resolv.conf 0777
debugfs -R 'stat /etc/systemd/system/multi-user.target.wants/ju-jail-guest-agent.service' guest-rootfs.ext4 |
  grep -F 'Fast link dest: "../ju-jail-guest-agent.service"'
debugfs -R 'stat /etc/resolv.conf' guest-rootfs.ext4 |
  grep -F 'Fast link dest: "/proc/net/pnp"'
e2fsck -fn guest-rootfs.ext4
printf '%s  %s\n' "$base_hash" "$base" | sha256sum --check --strict

agent_hash=$(sha256sum guest-agent | cut -d' ' -f1)
image_hash=$(sha256sum guest-rootfs.ext4 | cut -d' ' -f1)
jq --arg image "$image_hash" --arg binary "$agent_hash" --arg base "$base_hash" \
   --argjson size "$(stat -c%s guest-rootfs.ext4)" '
  .configuration.guest_agent_protocol = 1 |
  .configuration.guest_agent_exec = true |
  .configuration.guest_agent_files = true |
  .configuration.guest_agent_streams = true |
  .configuration.guest_agent_network = true |
  .artifacts += [{
    role: "ubuntu_guest_agent_ext4",
    version: "guest-agent-protocol-1-streams",
    architecture: "x86_64",
    sha256: $image,
    size_bytes: $size,
    base_sha256: $base,
    agent_sha256: $binary,
    recipe: "scripts/build-guest-image.sh"
  }]' "$manifest" > guest-boot-artifacts.json
sha256sum guest-agent guest-rootfs.ext4 guest-boot-artifacts.json > SHA256SUMS
sha256sum --check --strict SHA256SUMS
unlink installed-agent
unlink installed.service
unlink image.debugfs
unlink agent.service
