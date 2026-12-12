#!/usr/bin/env bash
set -euo pipefail
umask 077

deploy_dir=$(cd -- "$(dirname -- "$0")" && pwd)
# shellcheck disable=SC1091
source -- "$deploy_dir/lib.sh"

load_deploy_env "${1:-}"

[[ $(id -u) == 0 ]] || deploy_die "install.sh must run as root (try: sudo $0)"

stage=$STAGING_DIR
[[ -x $stage/runner ]] || deploy_die "missing staged runner; run deploy/stage.sh first ($stage)"
[[ -f $stage/supervisor.json ]] || deploy_die "missing staged supervisor.json; run deploy/render.sh or stage.sh"
[[ -f $stage/systemd/ju-jail-api.service ]] || deploy_die "missing staged units"

getent passwd "$GUEST_UID" >/dev/null || deploy_die "GUEST_UID $GUEST_UID does not exist on this host"
getent group "$GUEST_GID" >/dev/null || deploy_die "GUEST_GID $GUEST_GID does not exist on this host"
[[ -r $TLS_CERT_SRC && -r $TLS_KEY_SRC && -r $TLS_CA_SRC ]] \
  || deploy_die "TLS_CERT_SRC / TLS_KEY_SRC / TLS_CA_SRC must be readable"
[[ -r $TUNNEL_TOKEN_SRC ]] || deploy_die "TUNNEL_TOKEN_SRC must be readable"
openssl verify -CAfile "$TLS_CA_SRC" -verify_hostname "$API_HOSTNAME" "$TLS_CERT_SRC" >/dev/null \
  || deploy_die "TLS certificate failed openssl verify for hostname $API_HOSTNAME"

cd -- "$stage"
if [[ -f artifacts.sha256 ]]; then
  sha256sum --check --strict artifacts.sha256
elif [[ -n $ARTIFACTS_SHA256 ]]; then
  sha256sum --check --strict "$(realpath -- "$ARTIFACTS_SHA256")"
fi
sha256sum --check --strict runner.sha256

systemd-sysusers "$stage/ju-jail.conf"
frontend_uid=$(id -u "$API_USER")
frontend_gid=$(id -g "$API_USER")
[[ $frontend_uid != 0 && $frontend_gid != 0 ]] \
  || deploy_die "API_USER $API_USER must not be root"

install -d -o root -g root -m 0755 "$PREFIX/bin" "$PREFIX/tls" "$IMAGES_DIR"
install -d -o root -g root -m 0700 "$CONFIG_DIR" "$CONFIG_DIR/tls" "$WORKSPACE"
install -o root -g root -m 0755 "$stage/runner" "$PREFIX/bin/runner"
install -o root -g root -m 0644 \
  "$stage/vmlinux" "$stage/guest-rootfs.ext4" "$stage/guest-boot-artifacts.json" \
  "$IMAGES_DIR/"

(
  cd -- "$IMAGES_DIR"
  if [[ -f $stage/artifacts.sha256 ]]; then
    awk '/ (vmlinux|guest-rootfs\.ext4|guest-boot-artifacts\.json)$/ {print}' \
      "$stage/artifacts.sha256" >"$stage/installed-guest.sha256" || true
    if [[ -s $stage/installed-guest.sha256 ]]; then
      sha256sum --check --strict "$stage/installed-guest.sha256"
    fi
  fi
)
printf '%s  %s\n' "$(cut -d ' ' -f 1 "$stage/runner.sha256")" "$PREFIX/bin/runner" \
  | sha256sum --check --strict

jq -e \
  --argjson uid "$frontend_uid" \
  --argjson gid "$frontend_gid" \
  '.frontend_uid = $uid | .frontend_gid = $gid' \
  "$stage/supervisor.json" >"$stage/supervisor.local.json"
install -o root -g root -m 0600 "$stage/supervisor.local.json" "$CONFIG_DIR/supervisor.json"
install -o root -g root -m 0600 "$TLS_CERT_SRC" "$CONFIG_DIR/tls/api.crt"
install -o root -g root -m 0600 "$TLS_KEY_SRC" "$CONFIG_DIR/tls/api.key"
install -o root -g root -m 0644 "$TLS_CA_SRC" "$PREFIX/tls/origin-ca.crt"
install -o root -g root -m 0600 "$TUNNEL_TOKEN_SRC" "$CONFIG_DIR/tunnel-token"
install -o root -g root -m 0644 \
  "$stage/systemd/ju-jail-api.service" \
  "$stage/systemd/ju-jail-supervisor.service" \
  "$stage/systemd/ju-jail-cloudflared.service" \
  /etc/systemd/system/

if [[ -n $CLOUDFLARED_SRC ]]; then
  [[ -x $CLOUDFLARED_SRC ]] || deploy_die "CLOUDFLARED_SRC is not executable"
  install -o root -g root -m 0755 "$CLOUDFLARED_SRC" "$PREFIX/bin/cloudflared"
fi

if [[ -f $stage/r2-lifecycle.json && -n ${R2_ACCOUNT:-} ]]; then
  install -o root -g root -m 0644 "$stage/r2-lifecycle.json" "$CONFIG_DIR/r2-lifecycle.json"
fi

systemctl daemon-reload

if [[ $START_UNITS == 1 ]]; then
  systemctl enable --now ju-jail-supervisor.service ju-jail-api.service
  if [[ -x $PREFIX/bin/cloudflared ]]; then
    systemctl enable --now ju-jail-cloudflared.service
  fi
fi

printf 'installed Ju-Jail under %s (config %s)\n' "$PREFIX" "$CONFIG_DIR"
printf 'Apply Tunnel ingress with the rendered %s/tunnel.json via your Cloudflare workflow.\n' "$stage"
