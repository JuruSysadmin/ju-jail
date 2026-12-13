# Templates: D1 + R2 + host

O Runtime só inicia VMs a partir de templates **já materializados no host**
(`supervisor.json` → `templates[]`). O catálogo do console vive no D1. Os
artefatos imutáveis de publish ficam no R2 num prefixo dedicado, separado do
bucket/prefixo de transfers.

## Papéis

| Camada | Guarda |
| --- | --- |
| D1 `templates` | id, label, envelope CPU/RAM, digests, `build_id`, `r2_prefix` |
| R2 `templates/{build_id}/` | `vmlinux`, `guest-rootfs.ext4`, `guest-boot-artifacts.json` |
| Host `/var/lib/ju-jail/images/…` | cópia verificada por SHA-256 usada pelo Firecracker |

## Publish (operador)

1. Gere a imagem com `scripts/build-guest-image.sh`.
2. Escolha um `build_id` (ex.: `base-20260412`) e faça upload para
   `s3://$R2_TEMPLATES_BUCKET/templates/$build_id/`.
3. Insira/atualize a linha em D1 (`db/migrations/0002_templates.sql` no
   console) com digests e envelope (`vcpu_count` / `max_*`).
4. Rode o sync no host (abaixo) e regenere/reinstale `supervisor.json`.

Não misture objetos de template com `transfers/`. Use bucket ou prefixo
`templates/` sem lifecycle curto de transfer.

## Sync no host

```bash
# Exige credenciais R2 do operador e jq + aws CLI (S3-compatible).
BUILD_ID=base-20260412
PREFIX="templates/${BUILD_ID}"
DEST=/var/lib/ju-jail/images

aws s3 cp "s3://${R2_TEMPLATES_BUCKET}/${PREFIX}/vmlinux" "$DEST/vmlinux"
aws s3 cp "s3://${R2_TEMPLATES_BUCKET}/${PREFIX}/guest-rootfs.ext4" "$DEST/guest-rootfs.ext4"
aws s3 cp "s3://${R2_TEMPLATES_BUCKET}/${PREFIX}/guest-boot-artifacts.json" \
  "$DEST/guest-boot-artifacts.json"

# Confira digests contra a linha D1 / SHA256SUMS do build antes de reiniciar
# o supervisor.
```

O `deploy/render.sh` emite presets sobre a mesma imagem. Com
`NETWORK_UPLINK` / `NETWORK_POOL` / `NETWORK_DNS` / `NETWORK_ALLOW` no
`deploy/.env`, também inclui variantes com egress:

| id | vCPU | memória | rede |
| --- | --- | --- | --- |
| `base` | 1 | 256 MiB | não |
| `base-md` | 2 | 512 MiB | não |
| `base-lg` | 2 | 1024 MiB | não |
| `base-net` | 1 | 256 MiB | sim |
| `base-net-md` | 2 | 512 MiB | sim |
| `base-net-lg` | 2 | 1024 MiB | sim |

Sem `NETWORK_UPLINK`, só os presets offline entram no `supervisor.json`.
O host precisa de `net.ipv4.ip_forward=1`, `/dev/net/tun` e um pool
privado dedicado (fora das rotas existentes).

Após sync, reinicie o supervisor. Create com `template_id` inexistente no
host é rejeitado na API.

## Create

```json
{
  "template_id": "base",
  "ttl_seconds": 300,
  "vcpu_count": 1,
  "memory_mib": 256
}
```

`vcpu_count` e `memory_mib` são opcionais e devem caber no envelope do
template instalado. Não há `profile: offline`.
