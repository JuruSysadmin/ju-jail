# Templates no D1, R2 e host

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

Gere a imagem com `scripts/build-guest-image.sh` ou com o build por
linguagem. O diretório de publicação deve conter `vmlinux`,
`guest-rootfs.ext4` e `guest-boot-artifacts.json`. Para o build base, copie
para lá o kernel aprovado que o manifesto referencia. Use um diretório
com escrita restrita ao operador e espaço para uma cópia de staging.

Descreva os presets num JSON. Os hashes, o `build_id` e o prefixo R2 são
calculados pelo publicador.

```json
[
  {
    "id": "ruby",
    "label": "Ruby",
    "default_ttl_seconds": 300,
    "vcpu_count": 1,
    "memory_mib": 512,
    "max_vcpu_count": 1,
    "max_memory_mib": 512,
    "networking": false
  }
]
```

Execute primeiro o preview. Ele confere tamanho e SHA-256 do kernel e do
rootfs contra o manifesto e mostra as linhas que seriam registradas.

```bash
scripts/template-release.py publish build/images/ruby-20261213b ruby-20261213b presets.json
```

O envio usa Python 3.11+, AWS CLI com `put-object --if-none-match` e as
variáveis `R2_ACCOUNT`, `R2_TEMPLATES_BUCKET`, `D1_ACCOUNT_ID`,
`D1_DATABASE_ID` e `D1_TOKEN`. Configure credenciais R2 de leitura e
escrita no AWS CLI e um token D1 com permissão de escrita no catálogo.
O `--apply` congela os três arquivos em staging, verifica os hashes, faz
PUT condicional de cada objeto e confere o SHA-256 dos bytes lidos de
volta do R2. Só depois envia um `UPSERT` parametrizado ao D1 com todos os
presets de uma vez. Repetir o mesmo build aceita objetos idênticos já
existentes. Um conteúdo diferente sob o mesmo ID bloqueia a atualização do
catálogo e exige um novo `build_id`.
[Operações condicionais do R2](https://developers.cloudflare.com/r2/api/s3/conditional-operations/)
· [Consulta parametrizada no D1](https://developers.cloudflare.com/api/d1/methods/query/)

```bash
scripts/template-release.py publish build/images/ruby-20261213b ruby-20261213b presets.json --apply
```

A saída inclui o `manifest_sha256` retornado pelo catálogo. A validação
cobre a integridade dos artefatos. O smoke KVM continua sendo a verificação
de boot e das capacidades do guest.

Não misture objetos de template com `transfers/`. Use bucket ou prefixo
`templates/` sem lifecycle curto de transfer.

## Sync no host

```bash
# Use o manifest_sha256 do catálogo para fixar o manifesto no sync.
BUILD_ID=base-20260412 DEST=/var/lib/ju-jail/images/base-20260412 \
  EXPECTED_MANIFEST_SHA256="$MANIFEST_SHA256" scripts/sync-template-from-r2.sh
```

O sync confere tamanho e SHA-256 dos arquivos em staging antes de instalar
qualquer um deles. Com `EXPECTED_MANIFEST_SHA256`, também recusa um manifesto
divergente do catálogo. Um destino novo por build permite manter o build
anterior disponível enquanto o supervisor ainda aponta para ele. Depois do
sync, aponte `supervisor.json` para o novo diretório antes de reiniciar.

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

## Template por linguagem (ex.: Ruby)

Imagens de linguagem derivam da imagem instalada com guest-agent e só
adicionam runtime/toolchain (frameworks instalam sob demanda na sandbox
via pip/npm/gem quando o template tem egress). Todas as imagens derivam da
base com utilitários (`git curl jq ripgrep make`, build
`base-utilities-20261213`), então toda VM tem essas ferramentas; não há
template `cli` separado. O script desliga o automount do GNOME durante o
build: sem isso o udisks pode montar o ext4 em `/run/media` concorrendo
com o mount do build e alterar atimes (o hash do rootfs passa a divergir
do manifesto). A etapa de publish agora recusa essa divergência antes do
upload.

```bash
GUEST_PACKAGES="ruby-full build-essential" \
GUEST_IMAGE_VERSION="guest-agent-protocol-1-streams-ruby" \
  scripts/build-language-image.sh build/images/ruby-20261213b
```

O script exige sudo (loop mount/chroot), rede para apt e ~4 GiB livres;
ele confere os hashes da imagem e do kernel de origem contra o manifesto,
roda `e2fsck` ao final e grava `SHA256SUMS` no diretório de saída.
Publique o build com os presets `ruby` e `ruby-net` pelo mesmo comando de
publish e sincronize para um subdiretório de imagens.

```bash
BUILD_ID=ruby-20261213b DEST=/var/lib/ju-jail/images/ruby \
  EXPECTED_MANIFEST_SHA256="$MANIFEST_SHA256" scripts/sync-template-from-r2.sh
```

O `deploy/render.sh` emite `ruby` e `ruby-net` sobre esses artefatos
(kernel compartilhado com a base, rootfs/manifesto próprios). O publicador
gera as duas linhas com os mesmos digests verificados, com os envelopes e
as flags de rede de cada preset.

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
