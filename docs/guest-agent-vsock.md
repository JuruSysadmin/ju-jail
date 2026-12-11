# Fase 6 — Guest Agent e virtio-vsock

O transporte e o readiness da Fase 6.1 foram verificados em hardware real. A Fase 6.2 foi autorizada após essa validação.

## Evidência de entrada

- O checkout canônico é `/home/jurusysadmin/projetos/ju-jail/runner`.
  `make check` passou com Go 1.27.5 e govulncheck sem findings.
- O [smoke pós-correção da Fase 5.3](resource-admission.md#smoke-privilegiado-manual)
  passou no host real em 10 de dezembro de 2026. A unidade
  `ju-jail-admission-I3nxIKkF.service` saiu com `0/SUCCESS` em
  1 min 1,314 s. `TestRealFirstBoot` passou em 7,90 s e
  `TestRealResourceAdmission` em 53,35 s. O teste confirmou reap,
  cleanup, nova admissão após `Released` e integridade da imagem base.
  A unidade, o cgroup, os workspaces e o binário temporário foram removidos.
- A revisão independente da Fase 5.3 confirmou a correção da corrida
  original e passou 25 repetições dirigidas com race e shuffle. Registrou
  uma possibilidade de dial HTTP vazio tardio no transporte existente,
  sem reprodução de mutação cruzada. O novo dial vsock será síncrono com
  ownership até o fim do I/O.

## Contrato Firecracker

O Swagger 1.17.0 no commit `95f868c8e345b1cc8faccd1a3c910b4989dc3f58`
foi verificado pelo SHA-256 registrado em arquitetura,
`473a0a392927b407834b341bf5fbc7925524fedaf9d925e1bbbafb6a1f48c671`.
`PUT /vsock` é pré-boot. Requer `guest_cid` (mínimo 3, `u32` na
implementação) e `uds_path`. `vsock_id` está depreciado. Sucesso
retorna HTTP 204. Entrada inválida pode retornar 400 e o Swagger define
uma resposta padrão de erro. A mudança no cliente se limita a essa
operação usando a mutação existente por Unix socket. Um resultado
indeterminado de configuração aciona rollback do boot.
[Swagger fixado](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/firecracker/swagger/firecracker.yaml#L845).
[Tipo recebido pelo VMM](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/vmm/src/vmm_config/vsock.rs).

O Manager configura um caminho curto dentro do chroot, por exemplo
`/agent.sock`, derivado no host a partir do mesmo workspace privado
do supervisor. O sandbox ID e a identidade do workspace continuam
protegidos durante todas as operações que possam abrir o socket.
Propõe-se CID 3 no perfil inicial, com UDS distinto por instância, e
uma porta AF_VSOCK fixa e não privilegiada para o agente. A 6.1 deverá
verificar que dois guests com o mesmo CID e UDS distintos permanecem
isolados. O host conecta ao UDS e envia `CONNECT <porta-do-guest>\n`.
Valida em seguida `OK <porta-atribuída-no-host>\n`, com comprimento e
deadline limitados, preservando quaisquer bytes já recebidos no buffer
para o protocolo do agente. Firecracker fecha a conexão se o listener
do guest ainda estiver indisponível. A primeira versão só inicia
conexões no host e cria zero listeners de retorno `uds_path_<PORT>`.
[Transporte Firecracker v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/vsock.md).

## Alternativas e recomendação

| Decisão | Alternativas | Recomendação |
| --- | --- | --- |
| Protocolo | JSON tipado com comprimento explícito, formato binário próprio ou RPC existente | JSON com `encoding/json`. Binário teria vantagem de tamanho para saída volumosa. RPC acrescentaria geração, dependências e semântica de transporte além das operações atuais. |
| Sessão | Uma conexão por operação ou conexão persistente multiplexada | Uma conexão por operação. O fechamento sinaliza cancelamento e cada operação tem seu próprio deadline. Sessão multiplexada exigiria IDs, roteamento, filas e políticas de desconexão compartilhada. |
| Listener no guest | `mdlayher/vsock` ou `x/sys/unix` direto | Avaliar `mdlayher/vsock@v1.4.0` como candidato fixo. Oferece `net.Listener`, peers e deadlines. Um listener direto exigiria ownership de FD, bloqueio, cancelamento e integração com I/O do Go. |
| Interface de execução | `Sandbox.Exec(ctx, Command) (Result, error)` ou handle de execução separado | `Exec` síncrono e tipado na 6.2. Uma execução por sandbox, recusa imediata quando ocupada. Um handle separado faria sentido com streaming ou operações assíncronas. |

A dependência candidata é MIT e seu módulo declara Go 1.26.0.
`x/sys` já está no Runtime em uma versão superior à solicitada pelo
módulo. A escolha final requer revisão do grafo MVS e govulncheck.
Considerar `ListenContextID` com CID local explícito ou wildcard para
dispensar a consulta a `/dev/vsock` feita pelo `Listen` padrão.
O agente deve validar no listener o CID remoto do host, 2. O CID
identifica a origem de transporte esperada e a seleção da sandbox
continua vinculada ao UDS privado da instância.
[Módulo candidato](https://github.com/mdlayher/vsock/blob/v1.4.0/go.mod).
[API AF_VSOCK em Go](https://pkg.go.dev/github.com/mdlayher/vsock@v1.4.0).
[Linux vsock(7)](https://man7.org/linux/man-pages/man7/vsock.7.html).

### Resultado da avaliação isolada

Um módulo temporário importou `mdlayher/vsock@v1.4.0` e compilou um
binário Linux amd64 estático com Go 1.27.5 e `CGO_ENABLED=0`.
`go mod verify` passou. O grafo de compilação inclui
`mdlayher/socket@v0.8.0`, `x/sync@v0.24.0`, `x/sys@v0.51.0` e,
inicialmente, `x/net@v0.62.0`. O govulncheck inicial não encontrou
vulnerabilidade alcançável, mas sinalizou GO-2026-7051 e GO-2026-7052
no módulo `x/net`. Com `x/net@v0.64.0`, compilação e varreduras
de código e binário passaram sem avisos. O grafo de módulos também
lista `x/crypto@v0.60.0`, `x/term@v0.48.0` e `x/text@v0.44.0`
após o ajuste. Recomenda-se repetir a verificação com o grafo final da
implementação e manter o piso corrigido de `x/net`. O ensaio validou
a compilação, e a operação AF_VSOCK no guest depende do smoke da 6.1.
A Fase 6.1 incorporou `mdlayher/vsock@v1.4.0` com `x/net@v0.64.0`.
[Versão corrigida de x/net](https://github.com/golang/net/tree/v0.64.0).

## Fase 6.1 — Guest Agent e transporte

- Estender o cliente Firecracker e o boot existente para configurar
  vsock antes de `InstanceStart`. Manter o canal de controle HTTP e o
  de dados do guest privados e distintos.
- Criar o executável Linux amd64 e o menor pacote interno que tenha
  responsabilidades reais de transporte e protocolo. Iniciar o agente
  por systemd com identidade dedicada, permissões mínimas, logs limitados
  e apenas mensagens de handshake. O host fala AF_UNIX. AF_VSOCK fica
  no guest.
- Usar um frame com comprimento `uint32` big-endian e um envelope
  com versão `1`, tipo fechado e payload decodificado em struct.
  `Hello`, `HelloAck` e erro tipado bastam na 6.1. Uma operação por
  conexão dispensa ID de correlação nesta versão. Ler o cabeçalho
  integralmente, validar o limite antes de alocar, completar escritas
  parciais, rejeitar campos/tipos inválidos e fechar frames truncados
  ou grandes sem continuar a sessão. A versão incompatível encerra
  readiness com erro explícito.
- Manter evidências separadas para API do VMM, `InstanceStart`/estado,
  userspace no console e handshake compatível. Uma recusa de conexão
  antes de o agente subir permite nova tentativa de readiness dentro
  do mesmo orçamento de boot e TTL. Falhas definitivas de protocolo,
  saída do VMM ou fim do orçamento acionam rollback. Medir readiness
  do agente desde `InstanceStart` e latência do handshake válido.
- Reutilizar o squashfs aprovado e a receita ext4, injetando o binário
  e a unidade systemd numa árvore derivada. Fixar Go e ferramentas,
  construir Linux amd64 com `CGO_ENABLED=0`, normalizar metadados,
  registrar versões e hashes SHA-256 do executável e do ext4,
  verificar ext4 e conferir a imagem base intacta. Distinguir hashes
  locais de assinaturas upstream e manter a limitação de procedência
  do kernel. Confirmar byte a byte com rebuild antes de declarar
  reprodutibilidade.
  [Receita e manifesto atuais](first-boot-artifacts.md).
- Testes sem KVM para framing, versão, I/O parcial, tamanho, bounded
  admission de conexões, cancelamento, deadline e rollback durante
  readiness. Smoke opt-in em systemd delegado para boot, handshake,
  isolamento entre duas instâncias, reap, remoção e integridade da
  base. Entrega verificável sem contrato de execução.

## Fase 6.2 — Execução limitada de comandos

```go
result, err := sandbox.Exec(ctx, Command{
    Path: "/bin/echo",
    Args: []string{"Hello from Ju-Jail"},
})
```

`Path` e `Dir` são caminhos absolutos canônicos no guest. `Dir` começa em
`/` quando omitido. O agente inicia o executável diretamente e passa os
argumentos como recebidos, inclusive strings vazias. O diretório precisa
existir e permitir acesso à identidade do workload. O ambiente inicial
contém `PATH=/usr/bin:/bin`, `HOME=/nonexistent` e `LANG=C`. As únicas
sobrescritas permitidas são `LANG`, `LC_ALL`, `TERM` e `TZ`, sem duplicatas.
A entrada padrão é `/dev/null`. O ambiente e as credenciais do host ficam
fora do guest.

| Limite | Política |
| --- | --- |
| Pedido | 32 KiB de JSON, excluindo os 4 bytes do comprimento |
| Argumentos e caminhos | Até 64 argumentos. Cada argumento, caminho e valor de ambiente aceita até 4 KiB de UTF-8 sem NUL |
| Ambiente | Até quatro entradas da lista permitida |
| Resposta | 256 KiB de JSON. Stdout e stderr são bytes em base64 no protocolo |
| Saída | Até 64 KiB por stream. O primeiro byte excedente aciona cleanup. A resposta preserva até 64 KiB de cada stream como saída parcial |
| Duração | 30 s por padrão e como máximo. O contexto do consumidor e o TTL podem encerrar a espera antes. O guest tem prazo próprio e orçamento de 2 s para confirmar saída da árvore e reap direto, com prazos separados para I/O |
| Admissão | Uma execução por sandbox e uma conexão atendida por vez pelo agente. Ocupação no host retorna imediatamente. A fila de conexões é a finita do listener do kernel |
| Tarefas | 16 na folha por execução, incluindo threads, sob o teto de 64 tarefas da unidade |

### Protocolo e resultados

A versão 1 mantém o handshake existente e acrescenta os tipos `exec` e
`exec_result`. O manifesto declara `guest_agent_exec: true` para habilitar
`Exec`. Imagens da Fase 6.1 continuam aptas a realizar o handshake. Cada
conexão abre a porta VSock, transmite um frame com o comando e recebe um
frame terminal. O request inclui `path`, `args`, `dir`, `env` e
`timeout_ns`. A resposta tem status, `stdout`, `stderr` e `exit_code`.
Campos desconhecidos, mensagens truncadas e tamanhos acima do limite
encerram o protocolo. O servidor envia rejeição tipada para versão incompatível.

| Retorno | Significado |
| --- | --- |
| `nil` com resultado | Processo saiu. Qualquer valor de 0 a 255 é um resultado, com `128 + sinal` para saída por sinal |
| `ErrInvalidCommand`, `ErrExecutableNotFound`, `ErrCommandStart` | Entrada inválida, executável ou interpretador ausente, ou outra falha de início |
| `ErrCommandTimeout`, `ErrOutputLimit` | Limite do guest atingido. Pode retornar saída parcial e `ExitCode: -1` |
| `context.Canceled`, `context.DeadlineExceeded` | O consumidor cancelou ou terminou a espera. O timeout confirmado pelo guest também satisfaz `context.DeadlineExceeded` |
| `ErrExecUnavailable`, `ErrExecBusy`, `ErrSandboxClosed` | Imagem sem suporte, execução em andamento ou sandbox encerrando |
| `ErrTransport`, `ErrGuestProtocolVersion` | Falha no canal ou versão incompatível |
| `ErrOutcomeUnknown` | A transmissão do comando começou e faltou resposta terminal válida. Pode vir junto com cancelamento, prazo ou sandbox encerrada |

O fechamento da conexão solicita cancelamento no guest. O agente vigia
EOF ou dados adicionais enquanto executa e mantém o watchdog independente.
Uma resposta terminal completa confirma cleanup e prevalece sobre um
cancelamento local concorrente. Sem essa resposta, o consumidor pode
retornar antes do cleanup e deve tratar os efeitos do comando como
indeterminados. O transporte nunca repete uma execução.

### Supervisão e fronteira de privilégios no guest

A unidade systemd é a fronteira privilegiada dentro da microVM. O agente
usa UID 0 para administrar o subtree root-owned da própria unidade e
conserva apenas `CAP_SETUID` e `CAP_SETGID` para configurar a identidade
do filho. O parser e a supervisão compartilham esse processo. A unidade
restringe acesso a filesystem e devices, criação de sockets a AF_VSOCK e
mantém `NoNewPrivileges` herdado. O listener aceita apenas o CID do host.
Na inicialização, o agente valida a delegação, o estado de
`NoNewPrivileges`, as duas capabilities efetivas e permitidas, o
controlador pids e a disponibilidade de
`cgroup.kill`. O serviço usa `DelegateSubgroup=agent` para manter o processo
fora da raiz que habilita `+pids`.
[Delegação systemd](https://systemd.io/CGROUP_DELEGATION/).

`os/exec` usa `UseCgroupFD` para criar o filho na folha antes do
workload rodar. O filho troca UID e GID para 61000, sem grupos
suplementares e sem receber o descritor da folha. O UID é numérico e
está livre no ext4 base aprovado. O kernel só permite
migração com acesso de escrita aos controles pertinentes. A execução
distribui stdout e stderr em pipes separados. O agente faz um único
`Wait` do filho direto e aplica `cgroup.kill` inclusive após saída
normal, cobrindo os descendentes em outros grupos de processo ou sessões.
A folha só é removida após `cgroup.events` indicar `populated 0` e o filho
direto ter sido recolhido. O PID 1 do guest recolhe órfãos.
[Criação atômica no cgroup](https://man7.org/linux/man-pages/man2/clone.2.html).
[Controles cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html).

Uma falha de supervisão encerra o agente antes de aceitar outra execução.
O systemd é o supervisor de último recurso de todos os processos da
unidade. A sandbox continua dona do VMM, inclusive se o agente falhar ou
uma resposta se perder. Stop e TTL fecham a admissão de Exec, cancelam I/O
e seguem a política existente de parada e reap do VMM. O Manager mantém
ID e reserva até o cleanup físico e o fim dos acessos aos endpoints da
instância. A contagem de referências cobre Exec e o pedido de shutdown
simultaneamente.

### Imagem e smoke privilegiado da Fase 6.2

A receita gera o ELF Linux amd64 estático, o ext4 derivado, o manifesto
e `SHA256SUMS`, valida a imagem com e2fsck e verifica a base antes e depois.
Duas construções independentes com Go 1.27.5 e e2fsprogs 1.47.4
produziram os mesmos bytes nos quatro arquivos. A imagem base manteve
seu digest do manifesto aprovado.

| Artefato | SHA-256 local observado |
| --- | --- |
| `guest-agent` | `5e1631a6e4ab1b42f61ec95d6c8ce9439c960b0f4b127584ec00449e778f93ef` |
| `guest-rootfs.ext4` | `1d488ec830b000a6fe326e1ac9d75326a801ddeb881713338d531d0b06e28c56` |
| `guest-boot-artifacts.json` | `88d1e5b67b4bad0501a93bcdceaf5b5b07e7032ea0f3e92049a7b912250115c1` |

No host Linux x86_64 com KVM, systemd com `DelegateSubgroup=`, UID/GID
943 e Firecracker/jailer v1.17.0 instalados em `/opt/ju-jail`, use os
comandos abaixo.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
eval "$(mise env -s bash)"
build_dir=$(mktemp -d /tmp/jj-guest-6.2.XXXXXXXX)
base=/tmp/jj-phase4.s5JLCqEh/a.ext4
kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
scripts/build-guest-image.sh "$base" "$build_dir/image" &&
scripts/smoke-guest-agent.sh "$base" "$kernel" "$build_dir/image" exec
```

O último comando pede `sudo` para uma unidade transitória delegada.
Exija `PASS: TestRealGuestExec` e status zero da unidade. O teste
comprova boot, handshake, UID/GID, capabilities, membership e limites
no guest, argumentos e ambiente, stdout, stderr, exit code, timeout,
cancelamento e parada de descendentes em sessão própria. Uma nova
execução é admitida após cada cenário e exige que a folha anterior
tenha sido removida. A parada final verifica reap e remoção de
workspaces, sockets e cgroups do host. Um novo boot com o mesmo ID e
uma única vaga confirma devolução da reserva. O teste verifica também
o hash da imagem base.

No primeiro smoke da Fase 6.2 em hardware real, a unidade
`ju-jail-guest-KMg5LWUl.service` confirmou a API do VMM em 28,914826 ms,
userspace em 2,820427113 s após `InstanceStart` e handshake via vsock em
2,912659 ms. O teste confirmou também os quatro limites de cgroup do
host. A execução de `/bin/echo` falhou no startup com
`ErrCommandStart`. O teste falhou em 5,90 s e a unidade terminou com
status 1. A verificação posterior confirmou a remoção do cgroup da
unidade, do workspace e do diretório temporário do smoke.

O agente passou a devolver causas de startup de um conjunto fechado de
erros do Linux, preservando `errors.Is(err, ErrCommandStart)`. A resposta
carrega apenas a categoria do erro. A unidade
`ju-jail-guest-E5I9KuiJ.service` confirmou `EPERM` no lançamento e
terminou com status 1. Boot e handshake passaram novamente.

Um ensaio em QEMU/KVM com o mesmo kernel 6.18.65+, ext4 de referência e
systemd 255.4 reproduziu a falha. O agente tinha `CAP_SETGID` efetiva,
`clone3` entrou na folha e `setuid(61000)` devolveu `EPERM`. O systemd 255
retirava `CAP_SETUID` ao preparar o sandbox seccomp de uma unidade com
`User=root` explícito. A unidade corrigida usa a identidade root padrão
de um serviço de sistema, com `CapabilityBoundingSet` e seccomp
preservados. O ensaio após a correção confirmou stdout, stderr, exit
code, timeout, UID/GID, ausência de capabilities no workload, parada
do descendente em sessão própria e remoção da folha após cada comando.
[Ponto em que systemd v255 remove CAP_SETUID](https://github.com/systemd/systemd/blob/v255/src/core/exec-invoke.c#L4919-L4928).

Um segundo ensaio usou a imagem final sem modificar a unidade e
conectou pelo AF_VSOCK do QEMU/KVM. Passaram handshake, `echo`, stdout
e stderr separados, exit code 19, timeout, limite de saída, cancelamento
por desconexão e reutilização da folha cgroup.

### Resultado do smoke privilegiado da Fase 6.2

Em 11 de dezembro de 2026, o smoke com a imagem corrigida passou em
hardware real pelo caminho Firecracker/jailer. `TestRealGuestExec`
passou em 13,45 s. A unidade `ju-jail-guest-EUIsicxL.service` terminou
com `0/SUCCESS` em 13,478 s, com 5,331 s de CPU, pico de memória de
1,1 G e swap zero.

| Medição | Tempo observado |
| --- | ---: |
| Handshake inicial | 1,753928 ms |
| Execução de `echo` com cleanup no guest | 13,695333 ms |
| Timeout com cleanup no guest | 3,00150868 s |
| Cancelamento observado pelo consumidor | 4,001368732 s |
| Shutdown da sandbox com reap | 379,617631 ms |
| Handshake após reutilizar o ID | 924,568 µs |

O teste confirmou stdout e stderr separados, exit code, identidade
do workload, timeout, cancelamento e encerramento de descendentes em
sessão própria. A criação de novas folhas após saída normal, timeout e
desconexão confirmou a remoção dos cgroups anteriores. O reap, a remoção
dos sockets, do workspace e do cgroup do host e o novo boot com o mesmo
ID em um Manager com uma só vaga confirmaram a devolução da reserva.

Após o smoke, a verificação no host confirmou a remoção do cgroup da
unidade, de `/var/lib/jj-boot-4203902930` e do diretório temporário do
teste. Os checksums do binário, da imagem derivada e do manifesto
continuaram válidos. O SHA-256 do ext4 base continuou igual ao
manifesto aprovado.

## Construção da imagem e smoke da Fase 6.1

O manifesto derivado declara `guest_agent_protocol: 1` e o artefato
`ubuntu_guest_agent_ext4`. O Manager seleciona o digest derivado,
verifica os bytes que copia para o chroot e só entrega o handle após
userspace e handshake. O perfil base continua inicializando sem agente.
A conexão de readiness é fechada antes de o Manager entregar o handle
ou terminar o rollback. O deadline de boot e o TTL incluem a espera
pelo agente. O handshake comprova prontidão e compatibilidade de versão.

O [script de construção](../scripts/build-guest-image.sh) verifica o
ext4 base aprovado, compila o agente Linux amd64 com Go 1.27.5 sem CGO,
e injeta binário, unidade systemd e link de habilitação numa cópia
privada via debugfs. Usa timestamps fixos, verifica bytes, modos,
ownership e link, executa e2fsck e confere novamente o hash da base.
Na Fase 6.1, a unidade usava identidade dinâmica sem capabilities,
filesystem protegido e famílias de socket AF_VSOCK e AF_UNIX. Use
e2fsprogs 1.47.4, GNU coreutils, jq e o cache de módulos do Go. A
receita gera o manifesto e SHA-256 locais; as limitações de assinatura
e procedência do manifesto base continuam aplicáveis.

Duas construções independentes no host, com Go 1.27.5 e
e2fsprogs 1.47.4, produziram o mesmo binário, ext4 e manifesto por
comparação byte a byte. O ext4 base manteve seu digest aprovado.

| Artefato | SHA-256 local observado |
| --- | --- |
| `guest-agent` | `9f8bda74a9be26ed5ee684405b9ecb4fc25173430006483543987f17a28192c0` |
| `guest-rootfs.ext4` | `35b2c450c657118481775b8a83fb48d5463459dade294e58fa5fd0071ac441ea` |
| `guest-boot-artifacts.json` | `e8be059ac8f0d5b0ebc78c7609592d2375003dfe952e2fcc8115653e64d4eadc` |

Execute manualmente no host Linux x86_64 com KVM, Firecracker e jailer
oficiais v1.17.0, systemd com `DelegateSubgroup=`, UID/GID 943 e espaço
em `/var/lib` para duas cópias do rootfs. O último comando solicita
`sudo` para uma unidade transitória própria e habilita os controllers
somente dentro dessa unidade após validar a delegação. Os artefatos
resultantes ficam no diretório de trabalho indicado.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
eval "$(mise env -s bash)"
build_dir=$(mktemp -d /tmp/jj-guest-6.1.XXXXXXXX)
base=/tmp/jj-phase4.s5JLCqEh/a.ext4
kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
scripts/build-guest-image.sh "$base" "$build_dir/image" &&
scripts/smoke-guest-agent.sh "$base" "$kernel" "$build_dir/image"
```

Exija `PASS: TestRealGuestAgent` e saída zero. O smoke inicia o perfil
base com vsock para provar rollback quando o agente não escuta. Depois
comprova readiness em duas instâncias com UDS privados, reap, remoção
de sockets, cgroups e workspaces, nova admissão com o ID devolvido e
SHA-256 do rootfs base intacto. `SKIP` mantém o smoke pendente. Se a
unidade falhar, preserve seu nome e a saída; identifique os workspaces
pelo log e confirme a ausência de tarefas antes de remover resíduos.

## Resultado do smoke privilegiado

Em 10 de dezembro de 2026, o operador executou o smoke no host Linux
x86_64 com Go 1.27.5, Firecracker e jailer oficiais v1.17.0 e UID/GID
943. `TestRealGuestAgent` passou em 32,26 s. A unidade transitória
`ju-jail-guest-dzXQY5b0.service` registrou saída `0/SUCCESS` em
32,350 s, com 19,039 s de CPU, pico de memória de 984,4 M e swap zero.

| Instância | API do VMM | Userspace após InstanceStart | Agente pronto após InstanceStart | Handshake |
| --- | ---: | ---: | ---: | ---: |
| `agent-first` | 26,994992 ms | 2,119158146 s | 2,128893528 s | 9,718568 ms |
| `agent-second` | 52,323566 ms | 2,147685199 s | 2,150284343 s | 2,575319 ms |
| `agent-first` com ID reutilizado | 27,108357 ms | 1,922570332 s | 1,924443339 s | 1,855262 ms |

O smoke confirmou rollback após timeout de readiness num guest sem
agente, handshakes independentes em dois sockets Unix privados,
associação e os quatro limites de cgroup v2, reap, cleanup e reutilização
do ID após liberação. A verificação posterior no host confirmou a
remoção da unidade, do cgroup, do workspace e do diretório temporário
do teste, sem processo Firecracker ou jailer residual. Os hashes do
ext4 base e do derivado continuaram iguais aos dos respectivos
manifestos. Os tempos são observações de uma única execução.

## Risco registrado no socket HTTP do Firecracker

O cliente HTTP captura o caminho absoluto do socket. No Go 1.27.5,
`http.Transport` pode concluir um dial depois de um `RoundTrip`
cancelado; `CloseIdleConnections` cancela dials elegíveis e não
aguarda a saída de todos eles. Se um dial antigo já passou pela
checagem de cancelamento e o **mesmo caminho absoluto** for recriado
antes de `connect(2)`, ele pode abrir brevemente o socket HTTP da
nova instância, inclusive a sucessora com ID reutilizado. Um socket de
uma sandbox com outro caminho fica fora desse interleaving. O que
a análise encontrou foi uma conexão tardia potencial, sem demonstração
de entrega de uma requisição ou mutação na instância sucessora.
O risco nesta condição é uma conexão transitória no listener novo.
O dial do novo canal vsock deve ser síncrono e manter o ownership da
instância até terminar o I/O e fechar o socket. Esse era o comportamento
observado na Fase 6.2. A correção posterior está documentada na
[Fase 7.2](guest-networking.md#socket-físico-por-geração).
[Cliente HTTP](../internal/firecracker/client.go#L37).
[Transporte Go 1.27.5](https://github.com/golang/go/blob/go1.27.5/src/net/http/transport.go#L1587).

A análise de identidade por geração da Fase 7.1 está registrada em
[Guest Filesystem Operations](guest-filesystem.md#socket-http-do-firecracker).
