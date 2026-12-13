#!/usr/bin/env bash
set -euo pipefail
umask 077

deploy_dir=$(cd -- "$(dirname -- "$0")" && pwd)
# shellcheck disable=SC1091
source -- "$deploy_dir/lib.sh"

load_deploy_env "${1:-}"
deploy_export_for_subst
command -v jq >/dev/null || deploy_die "jq is required"
command -v envsubst >/dev/null || deploy_die "envsubst (gettext) is required"

mkdir -p -- "$STAGING_DIR/systemd"
tmpl="$deploy_dir/templates"

kernel_dst="$IMAGES_DIR/vmlinux"
rootfs_dst="$IMAGES_DIR/guest-rootfs.ext4"
manifest_dst="$IMAGES_DIR/guest-boot-artifacts.json"
ruby_rootfs_dst="$IMAGES_DIR/ruby/guest-rootfs.ext4"
ruby_manifest_dst="$IMAGES_DIR/ruby/guest-boot-artifacts.json"
python_rootfs_dst="$IMAGES_DIR/python/guest-rootfs.ext4"
python_manifest_dst="$IMAGES_DIR/python/guest-boot-artifacts.json"

scopes_json=$PRINCIPAL_SCOPES
jq -e 'type == "array" and length > 0' <<<"$scopes_json" >/dev/null \
  || deploy_die "PRINCIPAL_SCOPES must be a non-empty JSON array"

supervisor=$(jq -nc \
  --arg auth_mode cloudflare-access \
  --arg identity "$ACCESS_SERVICE_IDENTITY" \
  --arg pid "$PRINCIPAL_ID" \
  --argjson scopes "$scopes_json" \
  --arg socket "$SOCKET_PATH" \
  --arg workspace "$WORKSPACE" \
  --arg cgroup "$CGROUP_PATH" \
  --arg manifest "$manifest_dst" \
  --arg kernel "$kernel_dst" \
  --arg rootfs "$rootfs_dst" \
  --arg ruby_manifest "$ruby_manifest_dst" \
  --arg ruby_rootfs "$ruby_rootfs_dst" \
  --arg python_manifest "$python_manifest_dst" \
  --arg python_rootfs "$python_rootfs_dst" \
  --arg firecracker "$FIRECRACKER" \
  --arg jailer "$JAILER" \
  --argjson guest_uid "$GUEST_UID" \
  --argjson guest_gid "$GUEST_GID" \
  --argjson max_sandboxes "$MAX_SANDBOXES" \
  --argjson default_ttl "$DEFAULT_TTL_SECONDS" \
  --argjson max_ttl "$MAX_TTL_SECONDS" \
  '{
    auth_mode: $auth_mode,
    access_principals: [{
      service_identity: $identity,
      principal: {id: $pid, scopes: $scopes}
    }],
    socket: $socket,
    workspace: $workspace,
    cgroup: $cgroup,
    templates: [
      {
        id: "base",
        manifest: $manifest,
        kernel: $kernel,
        rootfs: $rootfs,
        vcpu_count: 1,
        memory_mib: 256,
        max_vcpu_count: 1,
        max_memory_mib: 256,
        networking: false
      },
      {
        id: "base-md",
        manifest: $manifest,
        kernel: $kernel,
        rootfs: $rootfs,
        vcpu_count: 2,
        memory_mib: 512,
        max_vcpu_count: 2,
        max_memory_mib: 512,
        networking: false
      },
      {
        id: "base-lg",
        manifest: $manifest,
        kernel: $kernel,
        rootfs: $rootfs,
        vcpu_count: 2,
        memory_mib: 1024,
        max_vcpu_count: 2,
        max_memory_mib: 1024,
        networking: false
      },
      {
        id: "base-net",
        manifest: $manifest,
        kernel: $kernel,
        rootfs: $rootfs,
        vcpu_count: 1,
        memory_mib: 256,
        max_vcpu_count: 1,
        max_memory_mib: 256,
        networking: true
      },
      {
        id: "base-net-md",
        manifest: $manifest,
        kernel: $kernel,
        rootfs: $rootfs,
        vcpu_count: 2,
        memory_mib: 512,
        max_vcpu_count: 2,
        max_memory_mib: 512,
        networking: true
      },
      {
        id: "base-net-lg",
        manifest: $manifest,
        kernel: $kernel,
        rootfs: $rootfs,
        vcpu_count: 2,
        memory_mib: 1024,
        max_vcpu_count: 2,
        max_memory_mib: 1024,
        networking: true
      },
      {
        id: "ruby",
        manifest: $ruby_manifest,
        kernel: $kernel,
        rootfs: $ruby_rootfs,
        vcpu_count: 1,
        memory_mib: 512,
        max_vcpu_count: 1,
        max_memory_mib: 512,
        networking: false
      },
      {
        id: "ruby-net",
        manifest: $ruby_manifest,
        kernel: $kernel,
        rootfs: $ruby_rootfs,
        vcpu_count: 1,
        memory_mib: 512,
        max_vcpu_count: 1,
        max_memory_mib: 512,
        networking: true
      },
      {
        id: "python",
        manifest: $python_manifest,
        kernel: $kernel,
        rootfs: $python_rootfs,
        vcpu_count: 1,
        memory_mib: 512,
        max_vcpu_count: 1,
        max_memory_mib: 512,
        networking: false
      },
      {
        id: "python-net",
        manifest: $python_manifest,
        kernel: $kernel,
        rootfs: $python_rootfs,
        vcpu_count: 1,
        memory_mib: 512,
        max_vcpu_count: 1,
        max_memory_mib: 512,
        networking: true
      }
    ],
    firecracker: $firecracker,
    jailer: $jailer,
    frontend_uid: 0,
    frontend_gid: 0,
    guest_uid: $guest_uid,
    guest_gid: $guest_gid,
    max_sandboxes: $max_sandboxes,
    default_ttl_seconds: $default_ttl,
    max_ttl_seconds: $max_ttl
  }')

if [[ -n ${NETWORK_UPLINK:-} ]]; then
  : "${NETWORK_POOL:?NETWORK_POOL required when NETWORK_UPLINK is set}"
  : "${NETWORK_DNS:?NETWORK_DNS required when NETWORK_UPLINK is set}"
  : "${NETWORK_ALLOW:?NETWORK_ALLOW required when NETWORK_UPLINK is set}"
  supervisor=$(jq -c \
    --arg pool "$NETWORK_POOL" \
    --arg uplink "$NETWORK_UPLINK" \
    --arg dns "$NETWORK_DNS" \
    --argjson allow "$NETWORK_ALLOW" \
    --argjson deny "${NETWORK_DENY:-[]}" \
    '. + {network: {pool: $pool, uplink: $uplink, dns: $dns, allow: $allow, deny: $deny}}' \
    <<<"$supervisor")
else
  supervisor=$(jq -c '
    .templates |= map(select(.networking | not))
  ' <<<"$supervisor")
fi

if [[ -n $R2_ACCOUNT ]]; then
  supervisor=$(jq -c \
    --arg account "$R2_ACCOUNT" \
    --arg bucket "$R2_BUCKET" \
    '. + {r2: {account: $account, bucket: $bucket}}' <<<"$supervisor")
fi
printf '%s\n' "$supervisor" >"$STAGING_DIR/supervisor.json"

jq -nc \
  --arg service "https://${API_LISTEN}" \
  --arg hostname "$TUNNEL_HOSTNAME" \
  --arg aud "$ACCESS_AUDIENCE" \
  --arg team "$ACCESS_TEAM_NAME" \
  --arg host_header "$API_LISTEN" \
  --arg origin_name "$API_HOSTNAME" \
  --arg ca_pool "$PREFIX/tls/origin-ca.crt" \
  '{
    config: {
      ingress: [
        {
          service: $service,
          hostname: $hostname,
          originRequest: {
            access: {audTag: [$aud], required: true, teamName: $team},
            httpHostHeader: $host_header,
            originServerName: $origin_name,
            caPool: $ca_pool,
            noTLSVerify: false
          }
        },
        {service: "http_status:404"}
      ],
      "warp-routing": {enabled: false}
    }
  }' >"$STAGING_DIR/tunnel.json"

deploy_subst "$tmpl/sysusers.conf.tmpl" "$STAGING_DIR/ju-jail.conf"
export STATE_DIRECTORY
deploy_subst "$tmpl/systemd/ju-jail-supervisor.service.tmpl" "$STAGING_DIR/systemd/ju-jail-supervisor.service"
deploy_subst "$tmpl/systemd/ju-jail-api.service.tmpl" "$STAGING_DIR/systemd/ju-jail-api.service"
deploy_subst "$tmpl/systemd/ju-jail-cloudflared.service.tmpl" "$STAGING_DIR/systemd/ju-jail-cloudflared.service"
deploy_subst "$tmpl/r2-lifecycle.json.tmpl" "$STAGING_DIR/r2-lifecycle.json"

printf '%s\n' "$STAGING_DIR" >"$STAGING_DIR/.staging-root"
printf 'rendered staging at %s\n' "$STAGING_DIR"
