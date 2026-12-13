# Deploy do Ju-Jail (bare-metal + Cloudflare Access)

Pacote plug-and-play em [`deploy/`](../deploy/): o operador preenche
**um** arquivo de configuração e gera units/JSON sem editar templates.
Nenhum valor de laboratório (conta Access, hostname ou hash de imagem)
fica versionado nos templates.

Alvo: Linux com systemd, KVM e jailer. A API escuta TLS em loopback; o
Tunnel Cloudflare publica o hostname. O supervisor roda como root (contrato
do jailer). A API roda como usuário dedicado, sem capabilities. Credenciais
(TLS, token do Tunnel) entram só por arquivos `0600` / `LoadCredential`.

## Visão geral

```text
deploy.env ──► render.sh ──► staging/{units,JSON}
artifacts  ──► stage.sh  ──► staging/{runner,vmlinux,rootfs,…}
staging    ──► install.sh (root) ──► host systemd
```

| Script | Função |
| --- | --- |
| [`deploy/render.sh`](../deploy/render.sh) | Lê `deploy.env`, valida, gera supervisor/tunnel/units |
| [`deploy/stage.sh`](../deploy/stage.sh) | Copia guest + builda `runner`, opcionalmente verifica checksums |
| [`deploy/install.sh`](../deploy/install.sh) | Instala binários, TLS, units; preenche UID/GID da API |

## 1. Configurar

```bash
# operador: deploy/.env (gitignored) — não faça commit
```

Campos em `deploy/.env` (gitignored). O secret do Service Token fica só no
consumidor. `ACCESS_SERVICE_IDENTITY` é o Client ID (`*.access`).
`GUEST_UID`/`GUEST_GID` devem existir no host. `R2_ACCOUNT` e `R2_BUCKET`
juntos ou ambos vazios. Sem `ARTIFACTS_SHA256`, o `stage.sh` gera
`artifacts.sha256` a partir dos inputs.

`WORKSPACE` deve ficar sob `/var/lib/…` para o `StateDirectory` do systemd.

## 2. Render + stage

Use Go na versão de `go.mod` (`GO_VERSION` no env). Passe kernel e o
diretório da imagem derivada (saída de
[`scripts/build-guest-image.sh`](../scripts/build-guest-image.sh)):

```bash
./deploy/stage.sh /path/to/vmlinux /path/to/derived
# equivalente a render + cópia de artefatos + go build
```

Ou só a config:

```bash
./deploy/render.sh
```

A saída vai em `STAGING_DIR` (default `./build/deploy-stage`, gitignored).

## 3. Instalar no host

Exige root e autorização operacional. Confirme `getent` para `GUEST_UID` /
`GUEST_GID`, Firecracker/jailer executáveis nos paths do env, e:

```bash
openssl verify -CAfile "$TLS_CA_SRC" -verify_hostname "$API_HOSTNAME" "$TLS_CERT_SRC"
sudo ./deploy/install.sh
```

`install.sh` cria o usuário da API via `systemd-sysusers`, grava
`supervisor.json` com `frontend_uid`/`frontend_gid` reais, instala TLS e
token do Tunnel, e faz `daemon-reload`. Com `START_UNITS=1` também
habilita/inicia as units (e o cloudflared se `CLOUDFLARED_SRC` foi
instalado).

Delegação de cgroups:
[systemd cgroup delegation](https://systemd.io/CGROUP_DELEGATION/).
O supervisor usa `UMask=0022` (o harness KVM); workspaces permanecem
`0700` e o socket do supervisor `0660`.

## 4. Tunnel e DNS

O staging inclui `tunnel.json` gerado do seu env. Aplique no Tunnel da
**sua** conta (CLI/`cf`/dashboard), preservando outras rotas se existirem.
Crie o CNAME proxied do `TUNNEL_HOSTNAME` para
`<tunnel-id>.cfargotunnel.com`. O token nunca vai na cmdline — só em
`LoadCredential`.

[Origin parameters](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/).

`httpHostHeader` é igual a `API_LISTEN` porque o frontend Go valida a
autoridade HTTP. `access.required`, `teamName` e `audTag` ativam Protect
with Access no conector.

## 5. Validação

Local (origin), após start:

```bash
systemctl show ju-jail-api.service -p User -p ActiveState
cacert="$PREFIX/tls/origin-ca.crt"
# substitua host/porta pelos valores do seu deploy.env
curl -sS --cacert "$cacert" \
  --resolve "$API_HOSTNAME:${API_LISTEN##*:}:127.0.0.1" \
  -H "Host: $API_LISTEN" \
  -o /dev/null -w '%{http_code}\n' \
  "https://$API_HOSTNAME:${API_LISTEN##*:}/healthz"
```

Smoke KVM da API (unidade isolada, sem Tunnel):

```bash
scripts/smoke-guest-agent.sh /path/to/base.ext4 /path/to/vmlinux /path/to/derived http
```

Smoke remoto: use o SDK publicado (`@ju-jail2/sdk`) e um arquivo de
ambiente **do consumidor** com o Service Token (Client ID + secret). Não
há path fixo de projeto Next.js neste repositório.

```bash
npm install @ju-jail2/sdk
# exemplo no repositório ju-jail-sdk; aponte a URL do seu TUNNEL_HOSTNAME
node --env-file=/path/to/consumer.env examples/smoke.mjs "https://$TUNNEL_HOSTNAME"
```

Testes unitários em `internal/access` e `internal/localapi` cobrem JWT
sintético; o caminho completo Access→Tunnel→origin exige a conta do
operador.

## Pressão de disco

O supervisor monitora os volumes de templates e workspaces e limita novas
criações quando falta espaço para copiar o rootfs e manter a margem de
operação. Veja [os limites e eventos no journal](phase-12-disk.md).

## Shutdown e recuperação

O systemd sinaliza o supervisor primeiro (`KillMode=mixed`); ele drena
HTTP e recolhe guests. Após uma queda, o supervisor limpa os cgroups,
workspaces e recursos de rede das sandboxes criadas com registro de
recuperação. Resíduos de sandboxes antigas e recursos de ownership
incerto exigem reconciliação manual antes do próximo start. Preserve
`.http-state` e `.socket-generation` durante a limpeza. Veja
[recuperação após crash](phase-12-recovery.md) e a documentação de
[KillMode](https://www.freedesktop.org/software/systemd/man/latest/systemd.kill.html).

## Migração a partir do kit de laboratório

Versões anteriores de `deploy/` traziam team Access, hostname e checksums
de um host específico. Esse conteúdo foi removido. Para migrar:

1. Crie `deploy/.env` com os valores **da sua** conta.
2. Exporte checksums atuais com `sha256sum` dos artefatos aprovados e
   aponte `ARTIFACTS_SHA256`, ou deixe `stage.sh` gerar o arquivo.
3. Re-renderize e reinstale; não reutilize JSON/units antigos chumbados.

O histórico de smoke Cloudflare de um host particular não faz parte do
contrato portável; rode o smoke remoto na sua conta após o install.
