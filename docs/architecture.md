# Arquitetura do Ju-Jail Sandbox Runtime

## Direção e implementação atual

A arquitetura anterior previa evolução para orquestração de microVMs com
VM Manager e Runner API, além de um Control Plane próprio na direção
inicial do produto. A direção aprovada concentra o Ju-Jail num runtime
de sandboxes locais, com Sandbox Manager interno e uma Sandbox HTTP API
consumida por um SDK TypeScript. A aplicação externa assume a orquestração
de agentes e os workflows de negócio.

O entrypoint `cmd/runner` mantém o serviço padrão e o subcomando `doctor`.
Os subcomandos `api` e `supervisor` formam a [API local](phase-8-http-api.md)
em dois processos, com contratos [OpenAPI 3.0.4](openapi.yaml).
`internal/config`, `internal/doctor`, `internal/firecracker`,
`internal/jailer` e `internal/runner` permanecem com seus contratos atuais.
O modo padrão permanece separado do supervisor de microVMs. As correções da
Fase 3.2 estão no commit `a764a99`, com testes e gates aprovados.
O PM aprovou a revisão independente e o smoke privilegiado com a release
oficial static PIE v1.17.0. Kernels e rootfs guest passam por aprovação
separada antes do primeiro boot.

A implementação atual e as entregas aguardando revisão estão no
[roadmap](roadmap.md). A [descrição do produto](product.md) define escopo,
consumidor, responsabilidades e segurança.

## Arquitetura pretendida

O diagrama mostra a direção das fases futuras. Sandbox HTTP API, Sandbox
Manager, Resource Management, Guest Communication, Guest Agent e SDK
ainda serão implementados. O Runtime exige Linux com acesso ao KVM.
A aplicação Next.js pode estar no mesmo host ou em outro ambiente, desde
que alcance o endpoint HTTP autenticado com os controles de segurança
definidos para a implantação.

```mermaid
flowchart TD
    subgraph Consumer["External Next.js Application"]
        A[AI Agents]
        T[Agent Tools]
        SDK[Ju-Jail TypeScript SDK]
        A --> T
        T --> SDK
    end

    SDK -->|Authenticated HTTP| API

    subgraph Runtime["Ju-Jail Runtime - Go"]
        API[Sandbox HTTP API]
        SM[Sandbox Manager]
        RM[Resource Management]
        GA[Guest Communication]
        PS[Process Supervisor]
        FC[Firecracker Client]

        API --> SM
        SM --> RM
        SM --> GA
        SM --> PS
        SM --> FC
    end

    PS --> J[Jailer]
    J --> VMM[Firecracker VMM]
    FC -->|Unix Socket| VMM
    VMM --> VM[Isolated microVM]
    GA -->|Virtio-vsock| G[Guest Agent]
    G --> W[Workload]
    VM --> G
```

## Módulos e camadas

| Camada | Conhecimento sob seu ownership |
| --- | --- |
| Firecracker Client, implementado | Contratos nativos Swagger 1.17.0, tipos, socket Unix, transporte, status HTTP e resultados indeterminados |
| Process Supervisor, implementado | Configuração do jailer, processo, reap, readiness da API, sinais, workspace e recuperação de cleanup |
| Sandbox Manager, implementado | Ciclo de vida interno, provisionamento, coordenação de recursos e mutações, rollback e encerramento da sandbox |
| Resource Management, implementado | Admissão local, reservas de CPU e memória de host, limites em cgroups v2 e TTL |
| Guest Communication, planejado | Transporte vsock, protocolo restrito/versionado, deadlines e handshake |
| Guest Agent, planejado | Execução e operações de arquivos dentro da microVM |
| Sandbox HTTP API local | Operações de sandbox, contratos tipados e separação de privilégios |
| TypeScript SDK, planejado | Interface de consumo, handles, serialização, erros e cancelamento |

Cada camada deve ocultar as decisões que coordena. O consumidor do SDK
precisa conhecer sandbox, comando, arquivo e resultado. Detalhes de VMM,
sockets, PID, chroot e comunicação com guest ficam dentro dos módulos
correspondentes. O SDK concentra conveniência e tipagem de consumo,
enquanto o Runtime governa recursos e aplica os limites de segurança.

O Runtime deverá atender várias sandboxes no host local. Control Plane próprio,
scheduler de cluster, distribuição multi-host, Kubernetes, dashboard
administrativo, LLMs e orquestração de agentes ficam fora do roadmap.

## Proposta de Sandbox HTTP API

A tabela resume o [desenho da Fase 8](phase-8-http-api.md), com rotas
propostas para o MVP offline. A API usará `net/http`, `encoding/json`,
`context.Context`, `log/slog` e um contrato OpenAPI 3 versionado.

| Método | Endpoint proposto | Responsabilidade |
| --- | --- | --- |
| GET | `/healthz` | Liveness do processo Runtime |
| GET | `/readyz` | Readiness do Runtime para atender ao contrato definido |
| POST | `/v1/sandboxes` | Criar sandbox |
| GET | `/v1/sandboxes/{id}` | Inspecionar sandbox |
| POST | `/v1/sandboxes/{id}/exec` | Executar comando no guest |
| PUT | `/v1/sandboxes/{id}/files` | Escrever arquivo no guest |
| GET | `/v1/sandboxes/{id}/files` | Ler arquivo no guest |
| DELETE | `/v1/sandboxes/{id}` | Fechar sandbox |

Readiness do Runtime, da API do VMM e do guest terão evidências próprias.
A exposição remota exigirá autenticação e autorização por ownership. A API local aplica limites de
recursos, tamanhos e timeouts. O contrato definitivo deverá esclarecer
idempotência, operações longas, erros e resultados indeterminados, path de
arquivos, desconexão e cancelamento. A API nativa do Firecracker permanece
acessível exclusivamente ao cliente interno pelo socket Unix configurado.

## SDK TypeScript e Guest Agent planejados

O SDK destina-se ao lado servidor do Next.js. Avaliar TypeScript strict,
fetch nativo, AbortSignal, pnpm, Vitest e tipos gerados do OpenAPI com
openapi-typescript/openapi-fetch quando reduzir divergência. Dependências
serão justificadas na implementação. As credenciais do Runtime pertencem
ao servidor, com serialização e erros tipados e sem contornar contratos
por `any`.

A interface inicial prioriza criar/inspecionar/fechar sandboxes, executar
comandos e ler/escrever arquivos. O nome npm e as assinaturas estão em
discussão. A [experiência pretendida](product.md#experiência-pretendida-do-sdk)
é ilustrativa. Streaming, diretórios, estatísticas, pause/resume e
snapshots precisam de necessidade concreta antes de ampliar essa interface.

O Guest Agent executará dentro da microVM. O protocolo host-to-guest será
tipado, versionado, limitado e restrito, preferencialmente sobre
virtio-vsock. Ele cobrirá readiness handshake, comandos com vetor de
argumentos, diretório e ambiente, exit code, stdout/stderr, cancelamento e
arquivos. SSH e conectividade IP ficam dispensáveis para essas operações.
O agente interno permanece independente do projeto Next.js e da lógica de IA.

A organização futura poderá introduzir `cmd/guest-agent`, módulos internos
para lifecycle, recursos, guest, storage, rede e API, além de
`api/openapi.yaml`, `sdk/typescript` e `examples`. Esses caminhos são
ilustrativos. Pacotes e diretórios surgirão com implementação concreta e
contratos revisados. O pivot mantém a estrutura funcional existente.

## Lifecycle e segurança futuros

A sandbox terá ownership, lifetime e expiração definidos no Runtime,
independentes da duração de requests HTTP ou funções serverless.
Comandos terão timeouts próprios e cancelamento explícito. Desconexão do
consumidor, falhas e ausência de close exigem política de recuperação
definida pelo Runtime. O SDK oferece close, mas o Runtime também precisa
garantir expiração e cleanup.

Código do guest é potencialmente não confiável. Admission e limites de
CPU, memória, storage e concorrência, filesystem por sandbox, rede
desabilitada por padrão, políticas explícitas e limites de stdout/stderr
e requests/responses acompanham as respectivas capacidades. O Runtime
valida entradas e ownership independentemente do SDK. Diretórios e
credenciais do host, sockets internos, devices e capabilities permanecem
protegidos. Requests de workloads executam comandos apenas no guest.
O [modelo do produto](product.md#ownership-e-segurança) reúne as restrições.

As seções seguintes descrevem os contratos internos já implementados.

## Contrato Firecracker

A referência é o [Swagger 2.0 do Firecracker v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/firecracker/swagger/firecracker.yaml),
no commit `95f868c8e345b1cc8faccd1a3c910b4989dc3f58`.
O arquivo `src/firecracker/swagger/firecracker.yaml` tem SHA-256
`473a0a392927b407834b341bf5fbc7925524fedaf9d925e1bbbafb6a1f48c671`.
Os binários Firecracker e jailer inspecionados reportaram v1.17.0.

O cliente manual com `net/http` cobre nove operações com modelos concretos.
A geração Swagger seria útil se a cobertura crescesse a ponto de justificar
manter um gerador e seu código de saída. O Firecracker Go SDK arquivado
inclui cliente gerado e orquestração de máquinas, além da superfície
necessária nesta fase.
A compatibilidade dos requests e responses é verificada por testes de
contrato contra os métodos, payloads e status da especificação.

| Operação | Método | Caminho | Sucesso |
| --- | --- | --- | --- |
| Descrever instância | GET | `/` | 200 e JSON |
| Ler versão | GET | `/version` | 200 e JSON |
| Configurar máquina | PUT | `/machine-config` | 204 |
| Configurar boot | PUT | `/boot-source` | 204 |
| Configurar drive | PUT | `/drives/{drive_id}` | 204 |
| Iniciar instância | PUT | `/actions` | 204 |
| Enviar Ctrl+Alt+Del | PUT | `/actions` | 204 |
| Pausar instância | PATCH | `/vm` | 204 |
| Retomar instância | PATCH | `/vm` | 204 |

Campos obrigatórios de requests são serializados mesmo com valor zero.
Ponteiros nos campos opcionais distinguem a omissão de valores explícitos.
O VMM valida valores e combinações dependentes da configuração, como
os campos exigidos para cada tipo de drive. Nas respostas de consulta,
campos obrigatórios ausentes ou nulos são tratados como violações do contrato.
O cliente aceita IDs de drive com caracteres URI não reservados ASCII e
rejeita IDs vazios e os segmentos `.` e `..`. O ID do corpo também é usado
no caminho, evitando divergência. Caminhos de kernel, initrd, drive e socket
de backend são interpretados na visão de filesystem do VMM, inclusive sob
o chroot do jailer. Campos enum do Swagger (`cpu_template`, `huge_pages`,
`cache_type`, `io_engine`) usam tipos nomeados com constantes; como tipos
string nomeados admitem valores arbitrários, o cliente valida os conjuntos
definidos antes de discar e rejeita valores fora deles com
`ErrInvalidValue`. O `action_type` e o `state` de `/vm` são internos e
fixados pelos métodos. O VMM continua autoridade final sobre combinações
dependentes (p. ex. SMT × vCPUs).

Para chamar o desligamento do guest, `SendCtrlAltDel` envia `SendCtrlAltDel`
pelo mesmo `PUT /actions`; o VMM continua rodando após a chamada e seu ciclo
de vida segue responsabilidade do dono do processo.

## Transporte e ownership

O chamador cria um `Client` com um caminho absoluto para o socket e dois
timeouts positivos. O timeout de conexão limita o dial. O de requisição
cobre a troca HTTP inteira, incluindo a leitura do corpo. O contexto de
cada chamada pode cancelar a operação ou impor um prazo menor.

Cada cliente possui seu próprio transporte. A autoridade HTTP interna é fixa
e o dial sempre usa o socket Unix configurado. O transporte dispensa proxies,
TLS e redirecionamentos. Toda resposta fecha o body. A leitura é limitada a
1 MiB e os headers a 64 KiB. O cliente mantém até uma conexão ociosa por
30 segundos. O dono chama `CloseIdleConnections` quando terminar de usar
o cliente. Para cancelar uma operação ativa, o chamador cancela seu contexto.

Um `Client` é seguro para uso concorrente — o `http.Transport` serializa o
acesso ao pool de conexões —, mas o cliente não serializa operações:
mutações concorrentes sobre a mesma microVM podem se intercalar no servidor
sequencial do Firecracker. Coordenar mutações por instância é
responsabilidade do futuro Sandbox Manager. O cliente HTTP mantém o
contrato de transporte e API.

## Falhas e testes

`errors.Is` e `errors.As` preservam a inspeção de causas como socket ausente,
permissão negada, conexão recusada, prazo excedido e cancelamento.
`HTTPError` registra operação, status, mensagem `fault_message` e a causa
quando disponível. O cliente sinaliza separadamente JSON inválido, violações
de contrato e corpos acima do limite. A mensagem de falha da API fica em
`FaultMessage` para inspeção explícita pelo chamador.

Operações mutáveis enviam um corpo sem possibilidade de replay pelo
transporte. `ErrOutcomeUnknown` indica que uma falha de transporte pode
ter ocorrido após a entrega ao VMM. Nesse caso, a ausência de resposta não
confirma que a operação deixou de ocorrer. O cliente não tenta reconciliar
estado ou repetir a operação.

Os testes usam `net.Listen` e `http.Server` sobre sockets temporários com
caminhos curtos para Linux e macOS. A suíte exercita payloads, erros, limites,
cancelamento, timeout, bloqueio de redirects, isolamento de TCP e liberação
de conexões. Ela roda sem KVM, privilégios elevados ou Firecracker instalado.

Testes de integração opt-in (`//go:build integration`, executáveis com
`make integration`) lançam o binário Firecracker v1.17.0 instalado — sem
jailer, sem boot de guest e sem privilégios — em socket e workspace
temporários, com kill e `Wait` garantidos em todos os caminhos e nenhum
processo residual. Requisito: binário `firecracker` v1.17.0 no `PATH`.
São validadas com sucesso as operações `GET /`, `GET /version`,
`PUT /machine-config` e `PUT /boot-source`/`PUT /drives/{id}` com arquivos
existentes; start, pause, resume e Ctrl+Alt+Del, bem como configurações
inválidas e arquivos ausentes, têm apenas os caminhos de erro (400 e o
`fault_message` real) validados. Boot completo de microVM continua fora de
escopo (exige kernel/rootfs reais e o fluxo do jailer) e a suíte de
integração não roda na suite unitária nem no CI padrão.

## Supervisão do jailer

`jailer.Start(ctx, config)` valida a configuração antes de reservar um
diretório privado por ID. O operador fornece os caminhos absolutos dos dois
binários e uma base privada preexistente, pertencente ao supervisor. Os
caminhos devem ser canônicos e controlados pelo operador ou por root. O
jailer e o Firecracker devem ser binários compatíveis da versão 1.17.0.
O ID aceita até 64 caracteres ASCII alfanuméricos ou hífens. UID e GID
designam a identidade não privilegiada dedicada ao VMM.

O supervisor reserva `<base>/<id>` com mkdir exclusivo e modo 0700 e usa
esse diretório como `--chroot-base-dir`. O socket `/api.sock` dentro do
chroot corresponde a `<base>/<id>/<nome-do-firecracker>/<id>/root/api.sock`
no host. A validação verifica o limite do endereço Unix. Um ID já existente
impede o startup, inclusive se outra inicialização estiver em progresso.
O cleanup verifica a identidade do diretório e remove sua árvore usando
um descritor da base. Uma troca de identidade é reportada para inspeção.

Os argumentos são passados a `exec.Command` em um vetor fechado. Sem
daemonização ou novo namespace de PID, o jailer faz exec do VMM no mesmo
processo. Para boot pelo Sandbox Manager, o supervisor cria e configura
uma folha exclusiva dentro da unidade delegada. O jailer usa cgroups v2
sem parâmetros de criação e recebe a folha em `--parent-cgroup`.
O supervisor confirma associação e limites antes de devolver o VMM ao
manager, que só então pode enviar InstanceStart. O
[perfil de recursos](resource-enforcement.md) explica a delegação e o smoke.
[Contrato do jailer v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/jailer.md)

Após um Start bem-sucedido do sistema operacional, uma goroutine assume
a única chamada a Wait. O processo mantém ownership do workspace até sua
remoção e o fechamento do descritor da base. A readiness consulta a API
1.17.0 com intervalo controlado e timeout. O chamador recebe o processo
quando a API está pronta e a saída ainda não foi observada.

Se startup falhar, Start tenta rollback com os prazos de encerramento,
independentemente do cancelamento do contexto de startup. Quando há processo
ativo ou cleanup pendente ao fim dessa tentativa, Start retorna um
`*Process` junto ao erro. O chamador deve guardar esse handle, observar
Wait e chamar Stop novamente para recuperar os recursos. Se o rollback
terminar, o handle retornado é nil. Depois da entrega bem-sucedida, cancelar
o contexto de startup preserva a vida do processo supervisionado.

### Admissão local e TTL

O Manager reserva vaga, quota de CPU e memória de host antes de provisionar.
A configuração do operador é comparada com os limites finitos observáveis
nos cgroups ancestrais. O TTL começa na reserva e cancela o startup ou
solicita encerramento após o boot. Se houver cleanup pendente, o Manager
mantém acesso ao handle pelo ID. O supervisor devolve a capacidade quando
termina o cleanup do workspace e do cgroup. [Admissão e smoke](resource-admission.md).

### Stop, reap e recuperação de cleanup

Cada chamada de Stop do supervisor usa um único deadline, o menor entre
ShutdownTimeout e o prazo do chamador. Após SIGTERM, a espera pela saída
usa até metade do tempo restante. Se necessário, o supervisor tenta SIGKILL
e usa somente o restante do mesmo prazo para observar reap e cleanup. Se a
saída já foi observada, toda a espera restante pode ser usada para o cleanup.
Falha de Kill retorna com sua causa. As operações de sinalização e o
agendamento continuam sujeitos ao sistema operacional.

O retorno de Stop é um retrato do estado observado. `Exit.Exited` indica
que o processo foi reaproveitado pelo sistema via Wait ou que Start não
chegou a iniciar um processo. `Exit.ResourcesReleased` indica que a remoção
do workspace, a remoção do cgroup se adquirido e o fechamento dos
descritores terminaram. Um retorno por deadline
usa `context.DeadlineExceeded`, e cancelamento usa `context.Canceled`.
A causa de sinalização ou cleanup é preservada com errors.Join.
Um sinal enviado com sucesso, inclusive SIGKILL, não comprova saída.

Done fecha após o único Wait, antes de o cleanup necessariamente terminar.
Wait limita sua espera pelo contexto e observa também a tentativa de
cleanup em curso, sem iniciar uma nova. O reaper continua supervisionando
o processo quando Stop ou Wait retorna antes da saída. O workspace é
mantido enquanto o processo estiver ativo. Saída do processo e liberação
dos recursos podem ser observadas separadamente pelo chamador.

A alternativa adotada é repetir cleanup pendente por Stop, aproveitando
a operação existente. Uma operação pública adicional exigiria que o
consumidor escolhesse entre dois caminhos para liberar a mesma instância.
Cada tentativa de cleanup é serializada dentro do módulo. Chamadas
concorrentes compartilham a tentativa em curso, e chamadas posteriores
podem repetir uma tentativa que falhou. Sucesso libera o descritor e
torna chamadas posteriores inócuas. A recuperação não repete Wait nem
sinaliza um processo já observado como encerrado.

Falhas de remoção preservam o descritor da base e a identidade do workspace.
Cada tentativa confere novamente a identidade. Um workspace substituído
é recusado, e recursos de terceiros são preservados. Cleanup parcial pode
ser retomado. O erro da tentativa corrente é devolvido ao chamador, e uma
recuperação bem-sucedida elimina essa pendência dos retornos posteriores.
O resultado original do processo permanece estável em Code, WaitErr,
Requested e Forced. O código -1 indica saída por sinal.

Uma tentativa de cleanup é executada em uma goroutine supervisionada por
seu canal de conclusão para que I/O lento não imponha espera ilimitada ao
consumidor. Seu deadline limita a espera, sem interromper operações de
filesystem já iniciadas. Não há retries de recuperação em background.
Em erro de Close, o descritor tem estado incerto: o erro é retido e o
descritor não é reutilizado nem fechado novamente. Essa falha permanece
reportada para intervenção. Recuperação após reinício do Runner continua
fora deste contrato.

SIGTERM solicita término do processo. Sua semântica não representa
shutdown do guest.
[Handlers de sinais da versão 1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/vmm/src/signal_handler.rs)

Os testes da Fase 3.2 reproduziram, antes da correção, a falha de recuperar
cleanup após restaurar o workspace original e o bloqueio de Stop após
cancelamento e falha de sinalização. A suíte usa subprocessos reais para
readiness, reap e saída tardia, e callbacks por instância nas fronteiras
de cleanup e Kill para injetar falhas determinísticas. Uma falha real de
SIGKILL em um VMM e um processo em estado de kernel não interrompível
permanecem cenários de ambiente, distintos das falhas controladas nos testes.

### Smoke privilegiado em Linux

O jailer precisa de privilégios para unshare de mount namespace, pivot_root,
chroot, criação de dispositivos, mudança de ownership e troca de UID/GID.
A identidade final precisa conseguir usar KVM no jail. O smoke exige um
host preparado para essas operações, inclusive em relação a mounts, seccomp
e política de dispositivos. Prepare uma sessão administrativa autorizada,
os binários em caminhos confiáveis no PATH e um UID/GID dedicado. Na raiz
do módulo, com esses números já definidos, execute:

```bash
export JU_JAIL_SMOKE_UID JU_JAIL_SMOKE_GID
go test -tags=jailer_integration -run '^TestRealJailer$' -count=1 -v ./internal/jailer
```

O teste cria uma base privada temporária, inicia jailer e VMM, consulta a
versão, termina o processo e verifica a remoção do workspace. Um resultado
SKIP indica falta de privilégios. A suíte comum usa um subprocesso de teste
e HTTP real sobre socket Unix. Em plataformas fora de Linux, Start e Stop
retornam ErrUnsupported. O pacote não expõe comando de boot de microVM.
