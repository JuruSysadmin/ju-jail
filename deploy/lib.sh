#!/usr/bin/env bash
set -euo pipefail

deploy_die() {
  printf '%s\n' "$*" >&2
  exit 1
}

deploy_repo_root() {
  cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd
}

load_deploy_env() {
  local repo env_file
  repo=$(deploy_repo_root)
  env_file=${1:-"$repo/deploy/.env"}
  [[ -f $env_file ]] || deploy_die "missing deploy env: $env_file"
  set -a
  # shellcheck disable=SC1090
  source -- "$env_file"
  set +a

  : "${STAGING_DIR:?STAGING_DIR is required}"
  : "${PREFIX:?PREFIX is required}"
  : "${CONFIG_DIR:?CONFIG_DIR is required}"
  : "${STATE_DIR:?STATE_DIR is required}"
  : "${IMAGES_DIR:?IMAGES_DIR is required}"
  : "${WORKSPACE:?WORKSPACE is required}"
  : "${SOCKET_PATH:?SOCKET_PATH is required}"
  : "${CGROUP_PATH:?CGROUP_PATH is required}"
  : "${GUEST_UID:?GUEST_UID is required}"
  : "${GUEST_GID:?GUEST_GID is required}"
  : "${API_USER:?API_USER is required}"
  : "${API_LISTEN:?API_LISTEN is required}"
  : "${API_HOSTNAME:?API_HOSTNAME is required}"
  : "${ACCESS_TEAM_DOMAIN:?ACCESS_TEAM_DOMAIN is required}"
  : "${ACCESS_AUDIENCE:?ACCESS_AUDIENCE is required}"
  : "${ACCESS_SERVICE_IDENTITY:?ACCESS_SERVICE_IDENTITY is required}"
  : "${PRINCIPAL_ID:?PRINCIPAL_ID is required}"
  : "${PRINCIPAL_SCOPES:?PRINCIPAL_SCOPES is required}"
  : "${MAX_SANDBOXES:?MAX_SANDBOXES is required}"
  : "${DEFAULT_TTL_SECONDS:?DEFAULT_TTL_SECONDS is required}"
  : "${MAX_TTL_SECONDS:?MAX_TTL_SECONDS is required}"
  : "${FIRECRACKER:?FIRECRACKER is required}"
  : "${JAILER:?JAILER is required}"
  : "${TLS_CERT_SRC:?TLS_CERT_SRC is required}"
  : "${TLS_KEY_SRC:?TLS_KEY_SRC is required}"
  : "${TLS_CA_SRC:?TLS_CA_SRC is required}"
  : "${TUNNEL_HOSTNAME:?TUNNEL_HOSTNAME is required}"
  : "${TUNNEL_TOKEN_SRC:?TUNNEL_TOKEN_SRC is required}"
  : "${GO_VERSION:=go1.27.5}"
  : "${R2_OBJECT_PREFIX:=transfers/}"
  : "${R2_MAX_AGE_SECONDS:=86400}"
  : "${START_UNITS:=0}"
  : "${ARTIFACTS_SHA256:=}"
  : "${CLOUDFLARED_SRC:=}"
  : "${R2_ACCOUNT:=}"
  : "${R2_BUCKET:=}"

  if [[ -z ${ACCESS_TEAM_NAME:-} ]]; then
    ACCESS_TEAM_NAME=${ACCESS_TEAM_DOMAIN#https://}
    ACCESS_TEAM_NAME=${ACCESS_TEAM_NAME%%.*}
  fi

  case "$WORKSPACE" in
    /var/lib/*) STATE_DIRECTORY=${WORKSPACE#/var/lib/} ;;
    *) deploy_die "WORKSPACE must be under /var/lib so systemd StateDirectory can own it (got $WORKSPACE)" ;;
  esac
  export STATE_DIRECTORY

  [[ $ACCESS_TEAM_DOMAIN =~ ^https://[a-zA-Z0-9.-]+\.cloudflareaccess\.com/?$ ]] \
    || deploy_die "ACCESS_TEAM_DOMAIN must look like https://team.cloudflareaccess.com"
  [[ $ACCESS_SERVICE_IDENTITY =~ ^[A-Za-z0-9_-]+\.access$ ]] \
    || deploy_die "ACCESS_SERVICE_IDENTITY must be a Service Token Client ID ending in .access"
  [[ $API_LISTEN =~ ^127\.0\.0\.[0-9]+:[0-9]+$ ]] \
    || deploy_die "API_LISTEN must be a literal loopback host:port"

  if [[ -n $R2_ACCOUNT || -n $R2_BUCKET ]]; then
    [[ -n $R2_ACCOUNT && -n $R2_BUCKET ]] \
      || deploy_die "set both R2_ACCOUNT and R2_BUCKET, or neither"
  fi

  if [[ $STAGING_DIR != /* ]]; then
    STAGING_DIR="$repo/$STAGING_DIR"
  fi
  STAGING_DIR=$(realpath -m -- "$STAGING_DIR")
  export STAGING_DIR
}

deploy_export_for_subst() {
  export PREFIX CONFIG_DIR STATE_DIR IMAGES_DIR WORKSPACE SOCKET_PATH CGROUP_PATH
  export GUEST_UID GUEST_GID API_USER API_LISTEN API_HOSTNAME
  export ACCESS_TEAM_DOMAIN ACCESS_TEAM_NAME ACCESS_AUDIENCE ACCESS_SERVICE_IDENTITY
  export PRINCIPAL_ID PRINCIPAL_SCOPES MAX_SANDBOXES DEFAULT_TTL_SECONDS MAX_TTL_SECONDS
  export FIRECRACKER JAILER R2_OBJECT_PREFIX R2_MAX_AGE_SECONDS STATE_DIRECTORY
  export TUNNEL_HOSTNAME
}

deploy_subst() {
  local src=$1 dst=$2
  # Allowlist only: unit templates may contain other $ sequences.
  envsubst '${PREFIX} ${CONFIG_DIR} ${STATE_DIR} ${IMAGES_DIR} ${WORKSPACE} ${SOCKET_PATH} ${CGROUP_PATH} ${GUEST_UID} ${GUEST_GID} ${API_USER} ${API_LISTEN} ${API_HOSTNAME} ${ACCESS_TEAM_DOMAIN} ${ACCESS_TEAM_NAME} ${ACCESS_AUDIENCE} ${ACCESS_SERVICE_IDENTITY} ${PRINCIPAL_ID} ${MAX_SANDBOXES} ${DEFAULT_TTL_SECONDS} ${MAX_TTL_SECONDS} ${FIRECRACKER} ${JAILER} ${R2_OBJECT_PREFIX} ${R2_MAX_AGE_SECONDS} ${STATE_DIRECTORY} ${TUNNEL_HOSTNAME}' \
    <"$src" >"$dst"
}

deploy_install_file() {
  local src=$1 dst=$2 mode=$3
  if [[ -e $dst ]] && [[ $(realpath -- "$src") == $(realpath -- "$dst") ]]; then
    chmod -- "$mode" "$dst"
    return 0
  fi
  install -o root -g root -m "$mode" "$src" "$dst"
}
