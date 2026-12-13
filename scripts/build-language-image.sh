#!/usr/bin/env bash
set -euo pipefail

# Deriva uma imagem guest com toolchain a partir da imagem instalada com
# guest-agent: copia o ext4, instala pacotes via chroot e atualiza o
# manifesto. Requer sudo (loop mount) e rede para apt. Uso:
#   GUEST_PACKAGES="ruby-full build-essential" \
#   GUEST_IMAGE_VERSION="guest-agent-protocol-1-streams-ruby" \
#     scripts/build-language-image.sh build/images/ruby-20261213

if [[ $# != 1 ]]; then
  printf 'Usage: %s OUTPUT_DIR\n' "$0" >&2
  exit 2
fi

output=$(realpath -m -- "$1")
source_image="${SOURCE_IMAGE:-/var/lib/ju-jail/images/guest-rootfs.ext4}"
source_manifest="${SOURCE_MANIFEST:-/var/lib/ju-jail/images/guest-boot-artifacts.json}"
source_kernel="${SOURCE_KERNEL:-/var/lib/ju-jail/images/vmlinux}"
image_version="${GUEST_IMAGE_VERSION:?GUEST_IMAGE_VERSION is required}"
packages_raw="${GUEST_PACKAGES:?GUEST_PACKAGES is required}"
read -ra packages <<<"$packages_raw"
if [[ ${#packages[@]} == 0 ]]; then
  printf 'GUEST_PACKAGES is empty\n' >&2
  exit 2
fi

sudo_prefix=()
if [[ $EUID -ne 0 ]]; then
  sudo_prefix=(sudo)
fi

# O automount do GNOME pode montar o mesmo ext4 em /run/media e corrompê-lo
# com um segundo mount concorrente; desligar durante o build e restaurar no fim.
automount_prev=""
if command -v gsettings >/dev/null; then
  automount_prev=$(gsettings get org.gnome.desktop.media-handling automount 2>/dev/null || true)
  gsettings set org.gnome.desktop.media-handling automount false || true
fi
restore_automount() {
  if [[ -n $automount_prev ]]; then
    gsettings set org.gnome.desktop.media-handling automount "$automount_prev" || true
  fi
}

mkdir -p -- "$(dirname -- "$output")"
min_free_kb=4194304
free_kb=$(df --output=avail -k -- "$(dirname -- "$output")" | tail -1 | tr -d ' ')
if [[ $free_kb -lt $min_free_kb ]]; then
  printf 'insufficient disk space: %s KiB available, %s KiB required\n' \
    "$free_kb" "$min_free_kb" >&2
  exit 1
fi

source_hash=$(sha256sum -- "$source_image" | cut -d' ' -f1)
manifest_hash=$(jq -er \
  '.artifacts[] | select(.role == "ubuntu_guest_agent_ext4") | .sha256' \
  "$source_manifest")
if [[ $source_hash != "$manifest_hash" ]]; then
  printf 'source image does not match the guest-agent artifact in the manifest\n' >&2
  exit 1
fi
kernel_hash=$(sha256sum -- "$source_kernel" | cut -d' ' -f1)
kernel_manifest_hash=$(jq -er \
  '.artifacts[] | select(.role == "guest_kernel") | .sha256' \
  "$source_manifest")
if [[ $kernel_hash != "$kernel_manifest_hash" ]]; then
  printf 'kernel does not match the guest_kernel artifact in the manifest\n' >&2
  exit 1
fi

mkdir -p -m 700 -- "$output"
cp --reflink=auto --sparse=always -- "$source_image" "$output/guest-rootfs.ext4"
cp -- "$source_kernel" "$output/vmlinux"

mnt="$output/mnt"
mkdir -p -m 700 -- "$mnt"
cleanup() {
  if mountpoint -q -- "$mnt"; then
    "${sudo_prefix[@]}" umount -R -- "$mnt"
  fi
}
trap 'cleanup; restore_automount' EXIT
stale_mount=$(findmnt -rn -S "$output/guest-rootfs.ext4" -o TARGET | head -1 || true)
if [[ -n $stale_mount ]]; then
  printf 'image already mounted at %s; unmount it first\n' "$stale_mount" >&2
  exit 1
fi
"${sudo_prefix[@]}" mount -o loop -- "$output/guest-rootfs.ext4" "$mnt"
"${sudo_prefix[@]}" mount -t proc proc "$mnt/proc"
"${sudo_prefix[@]}" mount --bind /dev "$mnt/dev"
"${sudo_prefix[@]}" mount -t devpts devpts "$mnt/dev/pts"
"${sudo_prefix[@]}" mkdir -p -- "$mnt/tmp"
"${sudo_prefix[@]}" chmod 1777 -- "$mnt/tmp"
"${sudo_prefix[@]}" rm -f -- "$mnt/etc/resolv.conf"
"${sudo_prefix[@]}" cp -- /etc/resolv.conf "$mnt/etc/resolv.conf"
"${sudo_prefix[@]}" mkdir -p -- "$mnt/var/cache/apt/archives/partial"
"${sudo_prefix[@]}" mkdir -p -- "$mnt/var/lib/apt/lists/partial"
"${sudo_prefix[@]}" mkdir -p -- "$mnt/var/log/apt"
"${sudo_prefix[@]}" chroot "$mnt" \
  env DEBIAN_FRONTEND=noninteractive LC_ALL=C apt-get update -qq
"${sudo_prefix[@]}" chroot "$mnt" \
  env DEBIAN_FRONTEND=noninteractive LC_ALL=C \
  apt-get install -y --no-install-recommends "${packages[@]}"
"${sudo_prefix[@]}" chroot "$mnt" apt-get clean
"${sudo_prefix[@]}" rm -rf -- "$mnt/var/lib/apt/lists"
"${sudo_prefix[@]}" rm -f -- "$mnt/etc/resolv.conf"
"${sudo_prefix[@]}" ln -s /proc/net/pnp "$mnt/etc/resolv.conf"
sync
cleanup
trap restore_automount EXIT
rmdir -- "$mnt"

e2fsck -fn "$output/guest-rootfs.ext4"
image_hash=$(sha256sum -- "$output/guest-rootfs.ext4" | cut -d' ' -f1)
image_size=$(stat -c%s -- "$output/guest-rootfs.ext4")
packages_json=$(jq -n --arg p "$packages_raw" \
  '$p | split(" ") | map(select(length > 0))')
jq --arg sha "$image_hash" --argjson size "$image_size" \
  --arg version "$image_version" --arg source_sha "$source_hash" \
  --argjson packages "$packages_json" '
  .artifacts |= map(
    if .role == "ubuntu_guest_agent_ext4" then
      .sha256 = $sha | .size_bytes = $size | .version = $version
      | .packages = $packages | .source_sha256 = $source_sha
    else . end)
  | if (.artifacts | any(.role == "ubuntu_guest_agent_ext4")) then .
    else error("guest agent artifact not found") end
' "$source_manifest" >"$output/guest-boot-artifacts.json"

(
  cd -- "$output"
  sha256sum guest-rootfs.ext4 vmlinux guest-boot-artifacts.json >SHA256SUMS
  sha256sum --check --strict SHA256SUMS
)
printf 'language image ready: %s\n' "$output"
