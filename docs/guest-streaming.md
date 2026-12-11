# Fase 7.3 — Streaming de arquivos e quota do workspace

A [validação em KVM da Fase 7.2](guest-networking.md#resultado-dos-smokes-em-kvm)
é o baseline. O limite anterior de 16 KiB pertence às mensagens de
`ReadFile` e `WriteFile`, que continuam disponíveis para imagens antigas.

## Pesquisa e decisões

| Referência inspecionada | Decisão para o Ju-Jail |
| --- | --- |
| Firecracker — [vsock](https://github.com/firecracker-microvm/firecracker/blob/v1.17.0/docs/vsock.md) e [dispositivos de bloco](https://github.com/firecracker-microvm/firecracker/blob/v1.17.0/src/vmm/src/devices/virtio/block/virtio/device.rs) | O socket Unix já entrega um transporte confiável para cada operação. Um disco extra é possível via virtio-block, mas exigiria provisionamento, montagem e orçamento de disco no host. |
| Firecracker Go SDK — [drive](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/main/client/models/drive.go) e [provisionamento](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/main/drives.go) | O SDK modela um arquivo de backing por drive. A expansão por drive não é necessária para suportar arquivos de 30 MiB. |
| E2B — [filesystem do SDK](https://github.com/e2b-dev/E2B/blob/main/packages/js-sdk/src/sandbox/filesystem/index.ts) e [histórico do streaming](https://github.com/e2b-dev/E2B/blob/main/packages/js-sdk/CHANGELOG.md) | Adotar payload binário incremental e aceitar uma fonte sem tamanho conhecido. O transporte existente fornece backpressure sem a camada HTTP. |
| Flintlock — [configuração Firecracker](https://github.com/liquidmetal-dev/flintlock/blob/main/infrastructure/microvm/firecracker/create.go) e [estudo de discos](https://github.com/liquidmetal-dev/flintlock/blob/main/docs/proposals/26-09-25-snapshot-restore/0204-option-b-blockfile.md) | Separar backing e lifecycle é pertinente a uma opção futura de discos. A gestão de volumes de containerd acrescentaria infraestrutura ao workspace efêmero atual. |
| Kata Containers — [protocolo CopyFile](https://github.com/kata-containers/kata-containers/blob/main/src/libs/protocols/protos/agent.proto) e [tratamento no agente](https://github.com/kata-containers/kata-containers/blob/main/src/agent/src/rpc.rs) | Limitar os segmentos e validar o total antes de publicar. Fluxo sequencial dispensa offsets, reabertura e retomada. |
| containerd/cgroups — [implementação cgroup v2](https://github.com/containerd/cgroups/blob/main/cgroup2/manager.go) | O consumo do tmpfs aparece dentro da memória da microVM. O limite e a reserva de memória por VM já limitam seu impacto agregado no host. |
| firecracker-containerd — [snapshotter](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/docs/snapshotter.md), [thin pool](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/docs/getting-started.md) e [testes de volumes](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/runtime/volume_integ_test.go) | Um pool fino precisa de capacidade e monitoramento próprios. Um ext4 dedicado poderia usar backing integralmente reservado e opcionalmente quotas nativas. Ambos excedem a necessidade do perfil atual. |
| mdlayher/vsock — [net.Conn e deadlines](https://github.com/mdlayher/vsock/blob/main/vsock.go) e [testes Linux](https://github.com/mdlayher/vsock/blob/main/vsock_linux_test.go) | Reutilizar `net.Conn`, deadlines e fechamento pelo contexto. |
| Vercel Sandbox — [exemplos de entrada e artefatos](https://vercel.com/docs/sandbox/examples) | Manter o caminho e a origem ou o destino como a interface pública. |

O protocolo mantém um cabeçalho JSON tipado de versão 1 e transmite conteúdo
em segmentos binários de até 64 KiB. Um terminador carrega a contagem total e
o SHA-256 calculados incrementalmente. Um corpo com comprimento prefixado
seria mais simples para uma fonte de tamanho conhecido, mas exigiria tamanho
antecipado, uma cópia de staging no host ou um caminho diferente para upload.
Base64 acrescentaria bytes e decodificação por segmento. O buffer reaproveitado
e as escritas síncronas propagam backpressure. A interface recebe caminho e
fluxo. Modo, ownership e nome do temporário seguem a política do workspace.
A biblioteca padrão fornece os
contratos de [I/O](https://pkg.go.dev/io), as operações de
[arquivo](https://pkg.go.dev/os) e o [SHA-256](https://pkg.go.dev/crypto/sha256).

O mesmo [tmpfs](https://docs.kernel.org/filesystems/tmpfs.html) privado do
workspace e do staging recebe limite de 96 MiB e 4096 inodes. O tamanho de
transferência é 40 MiB por arquivo, com até 120 s por operação e uma operação
simultânea por sandbox, incluindo Exec. Há espaço para duas cópias de 40 MiB
num workspace vazio, mas a substituição pode falhar com ENOSPC quando o
destino anterior e o restante do workspace ocuparem a quota. O limite de
bytes controla páginas alocadas. Arquivos esparsos podem ter tamanho lógico
maior, ainda sujeito ao limite de download. A quota cobre arquivos criados
por Exec dentro de `WorkspaceDir`, não outros mounts do guest.

A VM tem 256 MiB de RAM e o smoke reserva 512 MiB de memória de host por
sandbox. O workspace usa memória da VM, com a soma limitada pela admissão
de memória e pelos [cgroups do host](https://docs.kernel.org/admin-guide/cgroup-v2.html).
As cópias do rootfs já existentes ocupam disco e são limitadas pela
quantidade admitida de sandboxes, sem reserva global de bytes de disco.
A cota de instâncias deve caber na capacidade do volume que armazena as
cópias de 1 GiB, os kernels e os demais dados do operador. A transferência
não adiciona backing no host. O ext4 base tem 1 GiB lógico,
cerca de 295 MiB alocados no artefato local e inclui o Ubuntu. Os seus blocos
livres não são parte da quota. Reflinks Btrfs reduziriam cópias iniciais, mas
o crescimento de extents e o orçamento agregado ainda dependeriam do
filesystem e de [qgroups](https://btrfs.readthedocs.io/en/latest/Qgroups.html).

## Contratos das operações

`Sandbox.Upload(ctx, caminho, reader)` lê até EOF, com limite de 40 MiB.
O Guest Agent usa a mesma resolução com descritores e `openat2` dos
arquivos pequenos. O upload escreve em staging privado e faz rename
atômico após validar tamanho e digest. Falhas anteriores à publicação
removem o temporário e preservam o destino. O tmpfs é efêmero. A publicação
atômica não oferece durabilidade após perda de energia. Uma falha após
tentar enviar o terminador exige tratamento de `ErrOutcomeUnknown`, sem
replay automático.

`Sandbox.Download(ctx, caminho, writer)` lê um descritor fixado, com
tamanho inicialmente observado e validação do SHA-256 ao final. O Agent
rejeita alterações observáveis de tamanho, mtime, ctime ou número de links.
O conteúdo pode depender de escritas concorrentes e não é um snapshot.
Descarte o destino em caso de erro, pois ele pode conter dados parciais ou
ainda não verificados.

O contexto interrompe o socket e impede nova leitura ou escrita quando a
chamada corrente retorna. `io.Reader.Read` e `io.Writer.Write` arbitrários
podem bloquear além do deadline. O consumidor controla esse bloqueio e
pode usar fontes com cancelamento próprio. O Runtime mantém a operação e
sua reserva até o retorno da chamada, inclusive depois de Stop ou TTL.
Nesse intervalo o ID não pode ser reutilizado. Uma tentativa concorrente
recebe `ErrExecBusy`. Um manifesto antigo mantém Exec e a API de arquivos
pequenos. `Upload` e `Download` exigem a capacidade `guest_agent_streams`.

## Smoke manual em KVM

Este modo usa dados determinísticos, um máximo de duas microVMs e esgota
somente o tmpfs privado de uma delas. O script solicita sudo no terminal
do operador. Partindo de Bash no host que tem os artefatos da Fase 7.2:

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
eval "$(mise env -s bash)"
base=/tmp/jj-phase4.s5JLCqEh/a.ext4
kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
run_dir=$(mktemp -d "$HOME/.cache/ju-jail-stream.XXXXXXXX")
export GOTMPDIR="$run_dir"
scripts/build-guest-image.sh "$base" "$run_dir/derived" &&
  TMPDIR="$run_dir" scripts/smoke-guest-agent.sh "$base" "$kernel" "$run_dir/derived" stream
```

O teste imprime os bytes, tempo e taxa de upload e download, tempo de
cancelamento e de cleanup. Os picos cumulativos antes e depois de cada
transferência distinguem cgroup do VMM, RSS do Guest Agent, RSS do processo
do Runtime e cgroup da unidade systemd. A leitura da métrica do Agent usa
um Exec curto. Esses números descrevem a execução do smoke.

## Verificações realizadas

Passaram `make check`, `make integration` com Firecracker v1.17.0,
`go vet -tags=first_boot_integration ./...`, a suíte com race e shuffle,
30 repetições dos cenários selecionados de transferência, Stop, TTL e
gerações de sockets, e as builds Linux amd64 e macOS arm64.

A revisão independente verificou framing, integridade, publicação, quota
e ownership. O teste de regressão da revisão confirma que o cancelamento
entre escritas parciais impede uma nova chamada ao writer.

A imagem derivada passou em `e2fsck -fn` e nas verificações SHA-256. O
SHA-256 medido foi
`7941a1099e2003087142ccc4a6f4cefce7277b47f3cbb0951717175306cb9d62`.
O smoke compilou e reportou SKIP na execução sem privilégios.

### Primeira execução manual em KVM

A unidade `ju-jail-guest-hoKAEwLj.service` iniciou duas microVMs e verificou
o SHA-256 de 30 MiB no guest e no download. A segunda VM não encontrou o
arquivo da primeira. O upload interrompido retornou em 15,572 µs e o
digest do destino anterior foi preservado.

| Observação | Antes | Após upload | Após download |
| --- | ---: | ---: | ---: |
| Pico do cgroup do VMM (bytes) | 132599808 | 158396416 | 159404032 |
| Pico de RSS do Guest Agent (KiB) | 3880 | 3956 | 4036 |
| Pico de RSS do Runtime (KiB) | 14824 | 14824 | 14824 |
| Pico do cgroup da unidade (bytes) | 2426884096 | 2454265856 | 2487050240 |

O upload de 31457280 bytes levou 46,811 ms (640,88 MiB/s). O download
do mesmo volume levou 43,005 ms (697,59 MiB/s).

A unidade terminou com `1/FAILURE` na verificação da quota. O teste
redirecionava o diagnóstico de `dd` para um arquivo no próprio tmpfs
que acabava de preencher. A versão corrigida captura stderr via Exec
e exige a mensagem de ENOSPC.

### Resultado dos smokes em KVM

`TestRealGuestStreaming` passou em 12,56 s. A unidade
`ju-jail-guest-3g5yAJZD.service` encerrou com `0/SUCCESS` em 12,586 s.
O teste verificou o SHA-256 nos dois sentidos, o isolamento entre as VMs,
a preservação do destino após cancelamento e ENOSPC em Exec e Upload na
quota de 96 MiB. Também verificou reap, remoção do workspace, devolução
das duas reservas, reutilização dos IDs com sockets novos e integridade
das imagens base e derivada.

| Operação | Bytes | Tempo | Taxa |
| --- | ---: | ---: | ---: |
| Upload | 31457280 | 48,045 ms | 624,42 MiB/s |
| Download | 31457280 | 44,025 ms | 681,43 MiB/s |
| Cancelamento do upload | | 34,04 µs | |
| Cleanup das duas VMs e reservas | | 488,667 ms | |

| Pico observado | Antes | Após upload | Após download |
| --- | ---: | ---: | ---: |
| Cgroup do VMM (bytes) | 196050944 | 222310400 | 223178752 |
| RSS do Guest Agent (KiB) | 3876 | 3952 | 4036 |
| RSS do Runtime (KiB) | 14824 | 14824 | 14824 |
| Cgroup da unidade systemd (bytes) | 1672511488 | 1672511488 | 1672511488 |
