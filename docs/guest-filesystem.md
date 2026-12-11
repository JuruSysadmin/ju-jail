# Fase 7.1 — Guest Filesystem Operations

Use caminhos relativos ao workspace com `Sandbox.WriteFile` e
`Sandbox.ReadFile`. Para executar um script gravado ali, passe
`sandbox.WorkspaceDir` como `Command.Dir` e o nome relativo como
argumento do interpretador.

```go
err := s.WriteFile(ctx, "main.sh", script)
result, err := s.Exec(ctx, sandbox.Command{
    Path: "/bin/sh", Dir: sandbox.WorkspaceDir, Args: []string{"main.sh"},
})
data, err := s.ReadFile(ctx, "result.txt")
```

Cada operação transfere até 16 KiB de conteúdo, inclusive binário ou
vazio. O pai do arquivo deve existir. A escrita publica um arquivo novo
com modo `0660` e grupo 61000. A leitura depende das permissões POSIX
do arquivo e de seus diretórios. Resultados criados pelo workload com
modo `0600` ou `0660` podem ser ilegíveis para o Agent, que mantém seus
grupos anteriores. O chamador pode distinguir erros de caminho, tipo,
tamanho, espaço, I/O, `fs.ErrNotExist` e `fs.ErrPermission` com
`errors.Is`. `ErrExecBusy` indica ocupação do slot compartilhado com
Exec. Uma interrupção após envio de uma escrita pode devolver
`ErrOutcomeUnknown`.

## Workspace, protocolo e lifecycle

- O systemd monta um tmpfs privativo do serviço dentro de cada microVM,
  originalmente limitado a 16 MiB e 4096 inodes, com `nosuid,nodev`.
  A [Fase 7.3](guest-streaming.md) usa 96 MiB na nova imagem. O diretório pai
  pertence ao Agent e tem grupo dedicado ao workload. O workload de UID/GID
  61000 usa o subdiretório gravável. A área de staging fica em um
  diretório irmão, com acesso exclusivo do Agent e herança do GID 61000.
  A unit mantém `CAP_SETUID` e `CAP_SETGID` para lançar Exec. Os arquivos
  existem enquanto a microVM e o mount vivem.
- `openat2` usa descritores, `RESOLVE_BENEATH`, `RESOLVE_NO_SYMLINKS`
  e `RESOLVE_NO_XDEV`. A leitura inspeciona o inode com `O_PATH`,
  rejeita entradas que não sejam regulares ou tenham mais de um link e
  reabre o mesmo descritor por procfs para ler com as permissões do
  processo. A leitura limita a contagem mesmo se o inode crescer. A
  validação textual limita a sintaxe e o tamanho aceitos no protocolo.
  A fronteira efetiva vem da resolução no kernel e do mount separado.
- A escrita termina e fecha o arquivo temporário antes de publicar com
  `renameat` em relação ao pai já aberto. Falhas anteriores à publicação
  preservam o destino e removem o temporário. Se a folha trocar após a
  inspeção final, a troca pode substituir a entrada nova, pois rename
  opera no nome e nunca segue a folha. O descritor do pai continua
  vinculado ao diretório originalmente aberto, mesmo se ele for
  renomeado dentro do workspace. Exec e transferências são serializados
  e o Agent confirma cleanup do workload antes da próxima operação.
- O manifesto da imagem derivada anuncia `guest_agent_files` junto a
  `guest_agent_exec`. O protocolo v1 ganha tipos aditivos de leitura,
  escrita e resposta. O framing JSON continua com tamanho explícito
  validado antes de alocar o payload. O frame de arquivo tem teto de
  32 KiB. Um conteúdo de 16 KiB usa até 21.848 bytes em Base64 e um
  caminho de até 1024 bytes ocupa no máximo 6144 bytes após escapes.
  Cada conexão leva uma operação, com até 5 s de processamento no
  Agent e 9 s no cliente, sujeitos ao contexto e ao TTL da sandbox.
  Desconexão cancela o trabalho no Agent. Uma escrita já publicada
  permanece visível. O cliente envia cada operação uma vez.
- A transferência mantém a mesma referência que Exec no Manager até
  fechar a conexão e aguardar o encerramento da observação da VMM.
  Stop, TTL e saída da VMM bloqueiam operações novas e cancelam I/O
  ativo. O Manager mantém ID e reservas até cleanup e fim das
  referências. Cada instância inicia com seu próprio workspace.

## Pesquisa e reutilização

| Projeto e fontes inspecionadas | Aplicação nesta fase |
| --- | --- |
| Firecracker v1.17.0. [Muxer e testes Rust](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/vmm/src/devices/virtio/vsock/unix/muxer.rs), [testes de vsock](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/tests/integration_tests/functional/test_vsock.py) e [jailer](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs) | Reutilização do handshake Unix/vsock e referência para identidade física do jail. |
| Firecracker Go SDK. [Machine](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/ef254567cf5dfd40e096e6e8a7a32c25937463e0/machine.go) e [testes](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/ef254567cf5dfd40e096e6e8a7a32c25937463e0/machine_test.go) | Ownership do processo, socket configurável e cleanup em ordem inversa. O supervisor atual já cobre o lifecycle. |
| E2B. [SDK](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/filesystem/index.ts), [testes de payload](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/python-sdk/tests/test_filesystem_models.py) [upload](https://github.com/e2b-dev/infra/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/envd/internal/api/upload.go), [download](https://github.com/e2b-dev/infra/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/envd/internal/api/download.go) e [testes do envd](https://github.com/e2b-dev/infra/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/integration/internal/tests/envd/filesystem_test.go) | Referência para APIs tipadas, binário, permissões e upload concorrente. O envd oferece streaming HTTP e acessa tipos de arquivos adicionais. O contrato desta fase usa uma troca limitada para arquivos regulares. |
| Flintlock. [Plano de delete](https://github.com/liquidmetal-dev/flintlock/blob/a224969311887a7bede28f3c06959531d4063889/core/plans/microvm_delete.go) e [testes](https://github.com/liquidmetal-dev/flintlock/blob/a224969311887a7bede28f3c06959531d4063889/core/plans/microvm_delete_test.go) | Ordem de desmontagem e remoção de diretórios de estado e sockets, com identidade física no provisionamento. |
| Kata Containers. [`do_copy_file` e testes](https://github.com/kata-containers/kata-containers/blob/006b4553f4506d4a6d500926b695b51f14e6fd47/src/agent/src/rpc.rs#L2342) | Serve de referência para operações relativas a um descritor e publicação por rename. As transferências desta fase são inteiras e restritas a arquivos regulares. |
| containerd/cgroups. [Manager v2](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager.go) e [testes](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager_test.go) | Referência de cleanup do cgroup após o processo. A reserva continua sob o Manager existente. |
| firecracker-containerd. [Drive handler](https://github.com/firecracker-microvm/firecracker-containerd/blob/6052d721aea61a8cad3c347b0c07504ac95d869c/agent/drive_handler.go) e [testes de caminho](https://github.com/firecracker-microvm/firecracker-containerd/blob/6052d721aea61a8cad3c347b0c07504ac95d869c/agent/drive_handler_test.go) | Referência de mounts e validação de destino para um guest. Um tmpfs dedicado resolve a fronteira desta fase sem drives adicionais. |
| mdlayher/vsock. [Conexão](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock.go) e [testes de endpoint](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock_test.go) | Reutilização da dependência instalada, de deadlines e do fechamento de `net.Conn`. |

`os.Root` protege contra escapes e acompanha o diretório por descritor.
Sua semântica permite symlinks internos e cruzamento de mounts. As
flags do Linux permitem exigir a fronteira mais estrita desta operação
com `golang.org/x/sys/unix`, que já era uma dependência. A área de
staging no mesmo tmpfs permite rename atômico e evita a necessidade de
preservar um arquivo incompleto em disco.
[Go `os.Root`](https://go.dev/src/os/root.go),
[`openat2(2)`](https://www.man7.org/linux/man-pages/man2/openat2.2.html),
[`renameat(2)`](https://man7.org/linux/man-pages/man2/rename.2.html),
[Linux tmpfs](https://docs.kernel.org/filesystems/tmpfs.html) e
[systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#TemporaryFileSystem=).

## Socket HTTP do Firecracker

O [risco residual](guest-agent-vsock.md#risco-registrado-no-socket-http-do-firecracker)
foi avaliado nesta fase. Um endpoint físico que nunca se repete após a liberação da
instância impede que um dial HTTP antigo encontre a sucessora. Um
workspace exclusivo por geração também alcançaria isso, mas hoje o
ID alimenta a reserva do workspace, argv do jailer, cgroup e caminhos
derivados. Essa mudança exigiria separar o ID lógico de `Manager.Lookup`
da identidade física que o supervisor cria, valida e remove.

Um basename de socket exclusivo por geração seria uma alternativa menor.
Ele precisaria chegar de forma única ao argv do jailer, à readiness e
ao cliente usado por provisionamento e Stop. O limite Linux de
`sockaddr_un.sun_path` é 108 bytes incluindo o terminador. Preservar
os caminhos hoje aceitos exige considerar o comprimento do novo nome e
provar unicidade durante toda a janela do dial antigo. A semântica de
`Released` continua dependendo da devolução do ID e das reservas após
reap, cleanup e referências ativas. A Fase 7.1 manteve o transporte HTTP
existente e usa dial síncrono com referência de instância no vsock.
A [correção posterior](guest-networking.md#socket-físico-por-geração)
adotou endpoints exclusivos por geração.

## Smoke em KVM

Com Go 1.27.5 no PATH e os artefatos aprovados disponíveis, execute
a partir de `runner`. O segundo script solicita sudo para o unit
delegado no host. O teste verifica dois guests simultâneos, Exec,
conteúdos, fronteiras, falhas de filesystem, ausência de conteúdo em
novas gerações, reap, cleanup, reservas e digests.

```bash
base=/tmp/jj-phase4.s5JLCqEh/a.ext4
kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
image="$(mktemp -d "$HOME/.cache/ju-jail-files.XXXXXXXX")/derived"
scripts/build-guest-image.sh "$base" "$image"
scripts/smoke-guest-agent.sh "$base" "$kernel" "$image" files
```

## Verificação local

`make check`, `make integration` com Firecracker v1.17.0, `go vet` e
as builds Linux amd64 e macOS arm64 passaram. A suíte com race detector
e shuffle passou sem cache. Os casos selecionados de substituição de
caminhos, interrupção, escrita parcial e retenção de ownership passaram
em 30 repetições. A revisão independente verificou o protocolo,
permissões do mount e vínculo da operação à reserva.

Uma prova adicional em namespace Linux local executou o código de
workspace em tmpfs real, com o Agent limitado a `CAP_SETUID` e
`CAP_SETGID`. A prova confirmou acesso de um processo de UID/GID 61000,
negação de leitura de arquivo com modo zero, `ENOSPC` real e preservação
do arquivo anterior e limpeza de staging após a falha.

A imagem derivada passou no `e2fsck -fn` e na verificação dos digests.
O SHA-256 do ext4 derivado é
`279dc809796a54641a1cc278205ff05f8c7c98eb4570028c15e945f7b4c937dc`.

## Resultado do smoke privilegiado

A Fase 7.1 está tecnicamente aprovada. O operador executou
`TestRealGuestFiles` no host KVM com Firecracker e jailer v1.17.0.
O teste passou em 12,88 s. O unit `ju-jail-guest-TIOrzEVX.service`
terminou com `0/SUCCESS` em 12,909 s.

- Duas microVMs atingiram readiness, com verificação de membership e
  dos quatro limites do cgroup v2. O primeiro handshake levou
  1,03 ms na sandbox A e 1,93 ms na sandbox B.
- O script gravado via `WriteFile` executou via `Exec`. `ReadFile`
  recuperou conteúdo textual, binário e vazio. As duas microVMs
  mantiveram workspaces isolados.
- O teste confirmou a rejeição de caminhos fora da fronteira, symlinks,
  hard links, FIFOs, permissões insuficientes, arquivos acima do limite e
  escrita em tmpfs cheio. A publicação usa rename atômico, e a falha
  por `ENOSPC` preservou o arquivo anterior.
- As duas instâncias foram reaped, seus recursos e reservas foram
  liberados e ambos os IDs foram admitidos novamente, com workspaces
  vazios. Após a execução, o workspace do teste e o cgroup do unit
  estavam ausentes.
- Os digests do ext4 base e do derivado foram preservados. O SHA-256 do
  ext4 base permaneceu
  `89ebe0c100216b029f14a2feb3caef6e058a893a04f36292d6f8c0803ae7b993`.
