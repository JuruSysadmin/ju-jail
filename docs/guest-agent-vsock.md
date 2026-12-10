# Fase 6 — Guest Agent e virtio-vsock

O recorte de transporte e readiness da Fase 6.1 foi aprovado. A execução de comandos exige autorização separada.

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
A dependência ainda não foi incorporada ao Runtime.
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

- Adicionar somente `Sandbox.Exec(ctx, Command) (Result, error)`.
  Propor `Path` absoluto no guest, `Args []string`, `Dir` absoluto
  no guest e entradas de ambiente tipadas por nome e valor, com
  allowlist, duplicatas rejeitadas e defaults fixos. Não herdar o
  ambiente do host nem disponibilizar credenciais. Retorno com
  `Stdout` e `Stderr` em bytes separados e `ExitCode` para processo
  iniciado com saída conhecida. Exit code diferente de zero é um
  resultado de execução. Falha de startup, timeout, cancelamento,
  tamanho excedido, sandbox encerrada, incompatibilidade e falha de
  transporte têm erros distintos.
- Valores iniciais para teste e ajuste antes de estabilizar o contrato:
  frame máximo 256 KiB, pedido até 32 KiB, até 64 argumentos de 4 KiB,
  até 32 entradas de ambiente e 64 KiB por stream. O limite de frame
  inclui o overhead de JSON e da codificação base64 dos bytes.
  Uma execução e uma conexão ativa por sandbox, duração máxima inicial
  de 30 s limitada pelo TTL e pelo prazo do consumidor. O guest
  valida independentemente, limita memória e cancela em excesso de saída.
- Usar `os/exec` dentro do guest, com vetor de argumentos separado,
  identidade de workload distinta da do agente e sem shell implícito.
  Fechar a conexão no cancelamento; o agente observa EOF enquanto
  executa e mantém um deadline próprio. Fechamento ou timeout no host
  sem resposta terminal pode coexistir com resultado indeterminado
  depois de submeter a operação. Nenhum replay automático. Na conexão
  viva, uma resposta terminal só indica cleanup quando este foi
  confirmado.
  [Contrato Go de processos e pipes](https://pkg.go.dev/os/exec).
- Um grupo de processos permite sinalizar descendentes cooperativos.
  Um descendente que muda de sessão ou grupo pode escapar. Recomenda-se
  uma folha cgroup v2 por execução **dentro do guest**, com colocação
  antes do exec e encerramento da árvore, inclusive sob forks concorrentes.
  Verificar no guest a delegação systemd, `cgroup.kill`,
  `cgroup.events` e o caminho de criação atômica via
  `UseCgroupFD` ou lançamento por unidade systemd dedicada. Manter
  a troca de credenciais numa fronteira local pequena e auditável.
  O workload não recebe permissão de migração de cgroups. Confirmar
  o reap único do processo direto e o reap de órfãos pelo PID 1 do
  guest. Um grupo ocupado ou cleanup não comprovado impede nova
  execução; a microVM ainda pode ser encerrada pelo supervisor.
  [Cgroups v2](https://docs.kernel.org/admin-guide/cgroup-v2.html).
  [Criação de processo no cgroup](https://man7.org/linux/man-pages/man2/clone.2.html#DESCRIPTION).
- Coordenar admissão de Exec e Stop/TTL na sandbox. Encerramento fecha
  a admissão, cancela I/O e usa o mesmo orçamento de Stop. O Manager
  mantém ID e reserva até o reap do VMM, o cleanup físico e o fim das
  operações que ainda possam acessar o socket, conforme a Fase 5.3.
  Testar perda de transporte, cancelamento, execução concorrente com
  Stop/TTL, capacidade preservada e reutilização segura do ID.
- Smoke opt-in com comandos controlados para stdout, stderr, exit code,
  timeout/cancelamento e cleanup de um descendente que muda de sessão.
  Verificar cgroups de host, workspace, reserva e SHA-256 da base.
  Registrar as latências de execução e shutdown separadamente das
  métricas de boot e da duração total.

## Validação

A Fase 6.1 usa testes unitários sem root e smoke opt-in em uma unidade
systemd delegada. A Fase 6.2 depende de autorização separada.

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
A unidade usa identidade dinâmica sem capabilities, filesystem
protegido e famílias de socket limitadas a AF_VSOCK e AF_UNIX. Use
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
export PATH=/tmp/jj-go-patch.qJExo046/go/bin:$PATH
unset GOROOT
export GOTOOLCHAIN=local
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
associação e os quatro limites de cgroup v2, reap, cleanup e reuse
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
instância até terminar o I/O e fechar o socket. A revisão permanece
registrada e o transporte HTTP existente segue sem alteração.
[Cliente HTTP](../internal/firecracker/client.go#L37).
[Transporte Go 1.27.5](https://github.com/golang/go/blob/go1.27.5/src/net/http/transport.go#L1587).
