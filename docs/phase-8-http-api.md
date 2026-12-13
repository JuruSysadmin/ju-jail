# Fase 8 — Sandbox HTTP API local

Na entrega original da Fase 8, a API atendia um único consumidor confiável
no host, sem autenticação. A implementação atual ainda limita o frontend
HTTP a loopback, mas exige modo de autenticação explícito: `local` para
desenvolvimento confiável ou `cloudflare-access` para chamadas remotas. A
configuração remota está em [Cloudflare Access](cloudflare-access.md).

## Contrato

O documento [OpenAPI 3.0.4](openapi.yaml) descreve as rotas, tipos e erros.
Os templates instalados no supervisor mantêm o guest sem rede. O operador provisiona o
perfil e a capacidade de CPU, memória e armazenamento. O consumidor
recebe um ID sem significado fora da sua instância.

| Operação | Resultado |
| --- | --- |
| `POST /v1/sandboxes` | Criação com `Idempotency-Key`. `201` confirma prontidão do Guest Agent. |
| `GET /v1/sandboxes/{id}` | Estado `ready`, `closing` ou `released` e prazo enquanto a instância está reservada. |
| `POST /v1/sandboxes/{id}/exec` | Execução no guest com saída Base64 e status de saída, inclusive quando diferente de zero. |
| `GET` e `PUT /v1/sandboxes/{id}/files?path=…` | Leitura e escrita de até 16 KiB. |
| `GET` e `PUT /v1/sandboxes/{id}/files/stream?path=…` | Transferência binária incremental de até 40 MiB. |
| `DELETE /v1/sandboxes/{id}` | `204` confirma liberação. `202` mantém os recursos sob ownership do supervisor e aceita nova tentativa. |
| `GET /healthz` e `GET /readyz` | Saúde do frontend e prontidão do supervisor. Ambas respondem `204` em caso de sucesso. |

O consumidor deve ler o corpo do download até EOF e validar o trailer
`Ju-Jail-Result: ok` antes de usar os bytes. Um trailer de erro ou
ausente significa que a transferência precisa ser descartada. O SDK
futuro deve usar um cliente server-side que exponha trailers HTTP. A API usa HTTP/1.1 com
`application/octet-stream`; upload chunked e cancelamento são suportados
pelo transporte. SHA-256 e publicação atômica seguem o workspace da
[Fase 7.3](guest-streaming.md). Os problemas usam
`application/problem+json` com código estável e ID de correlação.
O supervisor nunca encaminha caminhos ou erros da infraestrutura ao
consumidor. [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457.html).

## Privilégios e configuração

O processo `runner supervisor` possui o Manager, o jailer e a delegação
cgroup v2. O processo `runner api` usa outro UID sem root nem capacidades
Linux. A API valida um endereço literal de loopback. O frontend rejeita
autoridades HTTP inesperadas, requests de navegador com Origin ou
Fetch Metadata e upgrades de protocolo. Esses filtros protegem a
fronteira local contra acessos incidentais via navegador.

O servidor não privilegiado encaminha as rotas permitidas pelo mesmo
HTTP sobre um socket Unix de propriedade root, grupo dedicado e modo
`0660`. A hierarquia de diretórios do socket pertence a root, com
escrita vedada ao grupo e a terceiros. `SO_PEERCRED` valida o UID
do frontend no supervisor e o UID root do supervisor no frontend.
O cliente do proxy cria uma conexão Unix por operação. A API não
fornece sockets de VMM ou caminhos do host.

O supervisor deve ficar sob uma unidade dedicada com
`Delegate=cpu memory pids`, `DelegateSubgroup=runner`,
`KillMode=control-group` e `TimeoutStopSec` de pelo menos 40 s.
O operador habilita os controllers dentro da unidade, cria o workspace
privado de propriedade root e prepara o diretório do socket. Use UIDs e
GIDs distintos para frontend e jailer. Exemplo da configuração JSON em um
arquivo de propriedade root protegido contra escrita por terceiros.

```json
{
  "auth_mode": "local",
  "socket": "/run/ju-jail/supervisor.sock",
  "workspace": "/var/lib/ju-jail/work",
  "cgroup": "/sys/fs/cgroup/system.slice/ju-jail-supervisor.service",
  "templates": [{
    "id": "base",
    "manifest": "/var/lib/ju-jail/images/guest-boot-artifacts.json",
    "kernel": "/var/lib/ju-jail/images/vmlinux",
    "rootfs": "/var/lib/ju-jail/images/guest-rootfs.ext4",
    "vcpu_count": 1,
    "memory_mib": 256,
    "max_vcpu_count": 1,
    "max_memory_mib": 256,
    "networking": false
  }],
  "firecracker": "/opt/ju-jail/firecracker/v1.17.0/firecracker",
  "jailer": "/opt/ju-jail/firecracker/v1.17.0/jailer",
  "frontend_uid": 944,
  "frontend_gid": 944,
  "guest_uid": 943,
  "guest_gid": 943,
  "max_sandboxes": 2,
  "default_ttl_seconds": 120,
  "max_ttl_seconds": 300
}
```

Os valores de UID, GID, caminhos e nome da unidade são exemplos de
operador. Após preparar o cgroup e os diretórios, inicie o supervisor na
sua unidade privilegiada e o frontend em outra unidade com
`User=ju-jail-api`, `Group=ju-jail-api` e `NoNewPrivileges=yes`.

```bash
runner supervisor --config /etc/ju-jail/supervisor.json
runner api --listen 127.0.0.1:8080 --supervisor-socket /run/ju-jail/supervisor.sock --auth-mode local
```

## Limites, replay e recuperação

A API aplica limites de headers e corpo, até 32 conexões e 16 requests
em andamento por processo, e prazo HTTP de 130 s. O Manager preserva
admission e os limites por VM de CPU, memória, armazenamento e operação
concorrente no guest. `max_sandboxes` aceita de 1 a 16, cada slot reserva
uma CPU e 512 MiB no host. A janela de boot e os deadlines do Guest Agent
continuam independentes de uploads e execuções. O frontend encaminha
desconexão ao supervisor.

Um ledger local, privado e limitado a 1024 criações grava a reserva antes
do provisionamento. Uma chave repetida com o mesmo TTL retorna o resultado
gravado. Enquanto a criação está em curso, o consumidor recebe
`operation_in_progress`. Outro TTL para a mesma chave recebe
`idempotency_conflict`. Resultados conhecidos ficam por pelo menos uma
hora. Registros sem conclusão após reinício retornam
`outcome_unknown` e conservam a chave. Exec e escrita têm envio único;
o consumidor deve tratar um resultado indeterminado como tal.

Cada supervisor mantém locks exclusivos no workspace e no cgroup
delegado. Na inicialização, verifica que não existem workspaces ou
cgroups residuais de instâncias. Recursos cuja liberação não pode ser
confirmada bloqueiam a inicialização; a remoção exige reconciliação pelo
operador. O serviço local pode voltar a operar quando os recursos da
instância anterior estiverem comprovadamente ausentes. O frontend
desliga suas admissões e drena HTTP por até 5 s antes de cancelar o
restante. O supervisor usa mais 30 s para parar instâncias; timeout
ou cleanup incompleto é reportado como falha. O cgroup da unidade
providencia contenção final. Readiness passa a falhar se o ledger
não puder registrar resultados.

Os sockets internos exclusivos por geração continuam documentados em
[Networking](guest-networking.md#socket-físico-por-geração). IDs da API
são opacos e não são fornecidos pelo usuário. Capacidade só volta ao
Manager após reap, cleanup e término do I/O pendente.

## Smoke manual

Em KVM, use uma imagem derivada da Fase 7.3 com streaming habilitado e
os artefatos aprovados. O script usa uma unidade temporária com rede do
host isolada e executa o frontend com o UID e GID do operador que
invocou o script. Execute como usuário comum com UID e GID próprios e
diferentes da identidade `ju-jail`. O script solicita sudo manualmente.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
eval "$(mise env -s bash)"
run_dir="$HOME/.cache/ju-jail-stream.vb0SgzfT"
boot_dir="${JU_JAIL_BOOT_DIR:-$run_dir/boot.LX2b1jJe}"
base="$boot_dir/a.ext4"
kernel="$boot_dir/vmlinux-6.18.65"
export GOTMPDIR="$run_dir"
TMPDIR="$run_dir" scripts/smoke-guest-agent.sh "$base" "$kernel" "$run_dir/derived" http
```

O teste cria duas sandboxes, executa `sha256sum` no guest, transfere
30 MiB, verifica isolamento, cancelamento, TTL, encerramento e ausência
de cgroups e workspaces. Recriar sandboxes após consumir o orçamento
comprova a devolução das reservas.

### Resultado do smoke em KVM

`TestRealLocalAPI` passou em **17,80 s** com Go 1.27.5, na unidade
`ju-jail-guest-DpKVCxFv.service`, encerrada com `0/SUCCESS` em 17,862 s.
O teste verificou o frontend sem privilégios, rejeição de escuta externa,
criação via HTTP, execução no guest, streaming de 30 MiB e SHA-256,
isolamento, cancelamento, TTL, encerramento, reap, cleanup e devolução
das reservas. O pico de memória da unidade de teste foi de 1,4 GiB.

Os artefatos temporários da Fase 7.2 foram recuperados pelo [manifesto e
receita de primeiro boot](first-boot-artifacts.md). Kernel, imagem base e
imagem derivada conferiram com os SHA-256 registrados. A primeira
execução passou nas verificações funcionais e falhou no encerramento do
frontend de teste. A repetição acima incluiu o ajuste que mantém o
processo filho sob supervisão até `SIGTERM` e reap.

## Pesquisa e reutilização

| Referência consultada | Aplicação ao desenho |
| --- | --- |
| [Firecracker v1.17.0, jailer](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs) e [testes da API](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/tests/integration_tests/functional/test_api.py) | Fronteira de privilégio, identidade do chroot e API interna. |
| [Firecracker Go SDK, Machine](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/ef254567cf5dfd40e096e6e8a7a32c25937463e0/machine.go) | Socket configurável e cleanup em ordem inversa. O supervisor local já detém essas responsabilidades. |
| [E2B, OpenAPI](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/spec/openapi.yml) e [cliente de sandbox](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/sandboxApi.ts) | Criação com chave idempotente, conflito concorrente, sinais da requisição e contratos tipados. |
| [Flintlock, configuração do VMM](https://github.com/liquidmetal-dev/flintlock/blob/main/infrastructure/microvm/firecracker/create.go) | As escolhas de provisionamento ficam no runtime que possui a microVM. O MVP local preserva o supervisor existente. |
| [Kata Containers, operações e testes do agent](https://github.com/kata-containers/kata-containers/blob/006b4553f4506d4a6d500926b695b51f14e6fd47/src/agent/src/rpc.rs) | Execução e arquivo pertencem ao guest. Preserve a fronteira de filesystem validada no Ju-Jail. |
| [containerd/cgroups, Manager v2](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager.go) e [testes](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager_test.go) | Referência para observar população e liberar cgroups. Reserva e cleanup continuam sob o Manager. |
| [firecracker-containerd, desenho do shim](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/docs/shim-design.md) | Criação, espera, delete e shutdown são responsabilidades distintas. O MVP usa o mesmo lifecycle Go via fronteira local pequena. |
| [mdlayher/vsock, implementação](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock.go) e [testes](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock_test.go) | Preserve transporte e deadlines do Guest Agent durante a adição da API externa. |
| [Vercel Sandbox](https://vercel.com/docs/sandbox) e [exemplos](https://vercel.com/docs/sandbox/examples) | Um handle pronto para o fluxo criar, executar, transferir e fechar. Semânticas de serviços gerenciados entram na avaliação quando houver necessidade no produto. |

Os contratos Go escritos à mão preservam a semântica do streaming e dos
trailers em uma superfície pequena. O modo strict do oapi-codegen
oferece adaptação e tipos gerados, mas ainda exige limites, verificação
do peer e regras do Manager. Evitar geração nesta etapa reduz as
dependências e mantém um único caminho para arquivos e streaming.
[Oapi-codegen](https://github.com/oapi-codegen/oapi-codegen),
[net/http e ReverseProxy](https://pkg.go.dev/net/http/httputil#ReverseProxy),
[SO_PEERCRED](https://man7.org/linux/man-pages/man7/unix.7.html),
[systemd KillMode](https://www.freedesktop.org/software/systemd/man/latest/systemd.kill.html).
