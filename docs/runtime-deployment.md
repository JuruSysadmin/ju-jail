# Deploy do Ju-Jail neste host

A API escuta com TLS em `127.0.0.1:8090`. O serviço jur-os-local-instance mantém a
porta 8080. O grupo `ju-jail-api` tem acesso ao socket privado `0660`, e
os processos conferem o UID de cada peer. O frontend usa UID próprio e
nenhuma capability. O supervisor roda como root porque o contrato do
jailer exige os privilégios de chroot, troca de identidade e preparação do
VMM. O VMM usa o usuário existente `ju-jail` (943:943). O perfil do
supervisor mantém os guests sem interface de rede. O conector roda com
identidade dinâmica e usa um arquivo de credencial entregue pelo systemd.

## Preparar o bundle

Use Go 1.27.5 no PATH e a imagem de Guest Agent com streaming do smoke
aprovado. O script recebe o kernel, o diretório da imagem derivada e um
novo diretório de staging. Copia os artefatos sem modificar a imagem base,
valida os cinco hashes fixados e registra o hash do binário produzido.

```bash
boot="$HOME/.cache/ju-jail-stream.vb0SgzfT/boot.LX2b1jJe"
derived="$HOME/.cache/ju-jail-stream.vb0SgzfT/derived"
stage="$HOME/.local/share/ju-jail/deploy-8090"
bash deploy/stage.sh "$boot/vmlinux-6.18.65" "$derived" "$stage"
```

## Instalar e validar localmente

Esta etapa exige autorização operacional. Execute em bash a partir da
raiz do Runner, com `stage`, `boot` e `derived` definidos como acima.
Confirme que `getent passwd 943` e `getent group 943` retornam
`ju-jail`. O supervisor exige caminhos canônicos. O caminho
`/var/lib/ju-jail/w` mantém espaço para os nomes dos sockets no chroot.
A diretiva `DelegateSubgroup=runner` mantém o supervisor fora da raiz
delegada para que o jailer possa criar os cgroups das instâncias.
O supervisor usa `UMask=0022`, como o harness KVM. Neste host,
`0077` impediu a criação da microVM. O diretório de workspaces
permanece privado em `0700` e o socket tem modo explícito `0660`.
[Delegação de cgroups pelo systemd](https://systemd.io/CGROUP_DELEGATION/).

```bash
set -euo pipefail
umask 077
(cd "$stage" && sha256sum -c --strict approved.sha256 runner.sha256)
sudo systemd-sysusers "$stage/ju-jail.conf"
frontend_uid=$(id -u ju-jail-api)
frontend_gid=$(id -g ju-jail-api)
sudo install -d -o root -g root -m 0755 /opt/ju-jail/bin /var/lib/ju-jail/images
sudo install -d -o root -g root -m 0700 /etc/ju-jail
sudo install -o root -g root -m 0755 "$stage/runner" /opt/ju-jail/bin/runner
sudo install -o root -g root -m 0644 "$stage/"{vmlinux,guest-rootfs.ext4,guest-boot-artifacts.json} /var/lib/ju-jail/images/
(cd /var/lib/ju-jail/images && sha256sum -c --strict "$stage/approved.sha256")
printf '%s  /opt/ju-jail/bin/runner\n' "$(cut -d ' ' -f 1 "$stage/runner.sha256")" | sha256sum -c --strict
# Extract only the public client identifier. The secret never enters this pipeline.
sed -n 's/^CF_ACCESS_CLIENT_ID=//p' "$HOME/nextjs-sdk/.env.local" |
  jq -e -R -s --argjson uid "$frontend_uid" --argjson gid "$frontend_gid" \
    --slurpfile cfg "$stage/supervisor.json" '
    rtrimstr("\n") as $identity |
    if ($identity | test("^[A-Za-z0-9_-]+[.]access$")) and $uid != 0 and $gid != 0
    then $cfg[0] | .frontend_uid = $uid | .frontend_gid = $gid |
      .access_principals[0].service_identity = $identity
    else error("invalid Service Token identity or frontend UID/GID") end' > "$stage/supervisor.local.json"
sudo install -o root -g root -m 0600 "$stage/supervisor.local.json" /etc/ju-jail/supervisor.json
sudo install -d -o root -g root -m 0700 /etc/ju-jail/tls
sudo install -d -o root -g root -m 0755 /opt/ju-jail/tls
sudo install -o root -g root -m 0600 "$origin_tls/"{api.crt,api.key} /etc/ju-jail/tls/
sudo install -o root -g root -m 0644 "$origin_tls/ca.crt" /opt/ju-jail/tls/origin-ca.crt
sudo install -o root -g root -m 0644 "$stage/"{ju-jail-api,ju-jail-supervisor}.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl start ju-jail-api.service
```

`origin_tls` contém a CA do origin e o certificado da API, emitido com
SAN DNS `sandbox-api.infrapilot.lat`. Verifique o certificado com
`openssl verify -CAfile "$origin_tls/ca.crt" -verify_hostname
sandbox-api.infrapilot.lat "$origin_tls/api.crt"` antes de instalar. O
systemd entrega o par TLS à API via `LoadCredential`.

O claim assinado é `common_name` em um JWT de aplicação, com valor igual
ao Client ID (já terminado em `.access`). O Go valida RS256, issuer,
audience e expiração antes de encaminhar a identidade ao supervisor.
[Claims de aplicação do Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/authorization-cookie/application-token/).

```bash
systemctl show ju-jail-api.service -p User -p MainPID -p ActiveState
systemctl show ju-jail-supervisor.service -p Delegate -p ControlGroup -p ActiveState
stat -c '%a %U:%G %n' /run/ju-jail/supervisor.sock
cat /sys/fs/cgroup/system.slice/ju-jail-supervisor.service/cgroup.subtree_control
ss -H -ltn 'sport = :8090'
api_origin=https://sandbox-api.infrapilot.lat:8090
api_tls=(--cacert /opt/ju-jail/tls/origin-ca.crt
  --resolve sandbox-api.infrapilot.lat:8090:127.0.0.1 -H 'Host: 127.0.0.1:8090')
test "$(curl -sS "${api_tls[@]}" -o /dev/null -w '%{http_code}' "$api_origin/healthz")" = 204
test "$(curl -sS "${api_tls[@]}" -o /dev/null -w '%{http_code}' "$api_origin/readyz")" = 401
test "$(sudo -u ju-jail-api curl -sS -o /dev/null -w '%{http_code}' \
  --unix-socket /run/ju-jail/supervisor.sock http://supervisor/readyz)" = 204
scripts/smoke-guest-agent.sh "$boot/a.ext4" "$boot/vmlinux-6.18.65" "$derived" http
sudo systemctl enable ju-jail-api.service
```

O smoke KVM existente usa a API local na unidade isolada. Os testes de
`internal/access` e `internal/localapi` cobrem JWT e autorização com
identidades sintéticas. A prontidão HTTP via Access com um JWT emitido
pela Cloudflare é parte do smoke remoto. Nenhum desses testes sozinho
valida todo o caminho.

Durante shutdown, o systemd sinaliza primeiro o supervisor e ele drena
HTTP, para e recolhe seus guests. Após falha, o systemd pode encerrar
processos remanescentes no cgroup da unidade. Workspaces persistentes ou
cgroups residuais bloqueiam startup e exigem reconciliação pelo operador.
O ledger preserva o resultado indeterminado de criações interrompidas.
Para recuperar, pare a API e o supervisor, confirme que o cgroup da
unidade não contém processos e confira os workspaces registrados no
journal. Reconcilie apenas recursos identificados da instância anterior,
preservando `.http-state` e `.socket-generation`, depois inicie a API
novamente e confira o socket e readiness. `KillMode=mixed` preserva a
oportunidade de cleanup do supervisor antes do SIGKILL final da unidade.
[Comportamento de KillMode no systemd](https://www.freedesktop.org/software/systemd/man/latest/systemd.kill.html).

## Ativar o Tunnel e executar o smoke

Após validação local, solicite autorização separada para o conector, DNS e
ingress. Use o Tunnel remoto dedicado `ju-jail-api`. Instale o binário
`cloudflared` verificado em `/opt/ju-jail/bin/cloudflared` e a unidade
`ju-jail-cloudflared.service` em `/etc/systemd/system/`. Capture pelo
CLI o token do Tunnel diretamente em um arquivo privado, instale-o em
`/etc/ju-jail/tunnel-token` como root com modo 0600 e remova a cópia de
staging. `LoadCredential` entrega o arquivo ao processo. O token não é
argumento da linha de comando.

A configuração inicial da API está em `deploy/tunnel.json`. Em um túnel
ativo com outras rotas, aplique a entrada da API preservando o restante
do ingress. O `caPool` e `originServerName` definem a CA e o nome
verificado no origin HTTPS. O
`httpHostHeader` precisa ser `127.0.0.1:8090` porque o Go valida a
autoridade HTTP. `access.required`, `teamName` e `audTag` ativam
Protect with Access no conector. Confirme a política Service Auth
existente antes de criar o CNAME proxied do hostname para
`<tunnel-id>.cfargotunnel.com`. Inicie o conector e use o hostname
protegido apenas para o smoke até a aprovação.
[Parâmetros de origin da Cloudflare](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/).

```bash
# tunnel_id é o UUID retornado por cf tunnels list --name ju-jail-api --is-deleted=false.
cf tunnels config update "$tunnel_id" --body "$(cat deploy/tunnel.json)"
cf dns records create --zone infrapilot.lat --body "$(
  jq -nc --arg target "$tunnel_id.cfargotunnel.com" \
    '{type:"CNAME", name:"sandbox-api.infrapilot.lat", content:$target, proxied:true, ttl:1}'
)"
sudo systemctl daemon-reload
sudo systemctl start ju-jail-cloudflared.service
```

```bash
npm --prefix ../sdk run build
node --env-file="$HOME/nextjs-sdk/.env.local" ../sdk/examples/smoke.mjs https://sandbox-api.infrapilot.lat
```

O script verifica a recusa de credencial ausente ou inválida, criação,
execução, leitura, escrita, upload e download de 30 MiB, hashes do guest
e do SDK, cancelamento e stop. O SDK exige o trailer `Ju-Jail-Result: ok`.
O script confirma readiness com a credencial válida e ocupa os dois
slots simultaneamente após o stop para confirmar que a capacidade voltou.
Confira os eventos de recusa do Access para comprovar que o bloqueio
ocorreu na borda, a recusa `401` ao origin direto com e sem JWT inválido,
e a ausência dos cgroups e workspaces após stop.

Para medir isolamento, autorize separadamente um segundo token na
aplicação e associe seu Client ID a um principal distinto com os mesmos
scopes. Execute `../sdk/examples/isolation-smoke.mjs` com um arquivo de
ambiente privado incluindo `SMOKE_SECOND_CLIENT_ID` e
`SMOKE_SECOND_CLIENT_SECRET`. O script verifica acesso próprio e recusa
cruzada em ambas as direções. Remova a autorização temporária após o teste.

Abra `https://playground.infrapilot.lat` com a identidade autorizada no
Cloudflare Access e exercite as cinco lições. Confira HTTPS, ausência de credenciais no
cliente, SHA-256 da lição de streaming e resultado de cleanup. A lição
tem limite próprio de 256 KiB. A prova de 30 MiB é a do smoke acima.
Se qualquer etapa falhar, pare o conector e retire a rota publicada do
smoke. Habilite o conector para boot só após aprovação.

### Evidência do smoke Cloudflare em 11/12/2026

O hostname respondeu `403` sem credencial e `401` com credencial
inválida. Com a credencial válida, a API respondeu `204` em `/readyz`
e o supervisor registrou operações do principal do playground. O
origin direto recusou JWT ausente ou inválido com `401`. Criação,
arquivos pequenos, execução de comando e stop passaram. O playground
com o SDK publicado passou as lições de criação e comando, arquivos,
ciclo de vida e timeout.

O SDK 0.2.0 publicado usa o transporte Node HTTP também em URLs HTTPS.
A correção local seleciona o transporte HTTPS para essas URLs e mantém
a validação do trailer. Uma prova local com TLS de confiança confirmou
upload, download e trailer. Pela Cloudflare, o upload em chunks de
30 MiB retornou `504` e a prova com tamanho declarado excedeu o prazo de
95 s. Uploads de 128 KiB com e sem tamanho declarado
retornaram `204`. Os downloads desses bytes retornaram `200` sem
`Ju-Jail-Result`, inclusive com `TE: trailers`. O smoke completo e
a liberação da rota ficaram bloqueados. A validação de isolamento
entre principals pela Cloudflare ainda requer a segunda identidade.
