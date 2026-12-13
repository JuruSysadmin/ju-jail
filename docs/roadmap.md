# Roadmap do Ju-Jail

A direção aprovada é um sandbox runtime local em Go/Linux/KVM, consumido
por aplicações TypeScript através de uma Sandbox HTTP API e de um SDK.
A descrição do produto está em [product.md](product.md), e as fronteiras
técnicas estão na [arquitetura](architecture.md).

## Estado da entrega

O roadmap descreve as capacidades e a evidência de cada entrega. Defina
os critérios da próxima tarefa, execute os gates, faça revisão independente
e valide em hardware real quando aplicável.

| Fase | Entrega | Estado e próximo marco |
| --- | --- | --- |
| 0 — Foundation & CI | Go, configuração, logging, graceful shutdown e quality gates | Implementado. Políticas e documentação consolidadas |
| 1 — Host Capabilities | Linux/arquitetura, CPU/memória, KVM ioctl API 12, TUN, cgroups v2, binários e doctor texto/JSON | Implementado. Doctor e CLI validados no host |
| 2 — Firecracker API Client | Cliente tipado por socket Unix, Swagger 1.17.0 fixado, erros e resultados indeterminados | Implementado, com integração real. Aprovação técnica da Fase 2.1 registrada |
| 3 — Process Supervisor & Jailer | Startup, readiness, sinais, reap, workspace e rollback | Implementado e aprovado tecnicamente pelo PM. Smoke privilegiado com release oficial v1.17.0 passou |
| 4 — MicroVM Lifecycle | Ciclo de vida interno da sandbox, primeiro boot real, kernel/rootfs, rollback, shutdown e cleanup | Smoke privilegiado PASS e aceito pelo PM |
| 5 — Resource Management | Admission de CPU/memória, limites de recursos, lifetime, concorrência limitada e cgroups v2 | Fase 5.1 com smoke real PASS e aprovação técnica. Fase 5.2 com smoke real PASS. A Fase 5.3 passou no smoke pós-correção e foi aceita pelo PM |
| 6 — Guest Agent & Vsock | Guest readiness, protocolo tipado e limitado, execução de comandos | Fase 6.1 validada em [hardware real](guest-agent-vsock.md#resultado-do-smoke-privilegiado). Fase 6.2 validada em [smoke Firecracker/jailer](guest-agent-vsock.md#resultado-do-smoke-privilegiado-da-fase-62) com saída `0/SUCCESS` |
| 7.1 — Guest Filesystem Operations | Leitura/escrita limitada em workspace privado e escrita atômica | Aprovada tecnicamente após [smoke privilegiado em KVM](guest-filesystem.md#resultado-do-smoke-privilegiado) |
| 7.2 — Networking | Isolamento e políticas explícitas de rede dos guests | [Smokes `files` e `network` passaram em KVM](guest-networking.md#resultado-dos-smokes-em-kvm) |
| 7.3 — Streaming File Transfer & Storage Quotas | Upload e download incrementais via vsock, quota nativa do workspace | [Smoke privilegiado passou em KVM](guest-streaming.md#resultado-dos-smokes-em-kvm) |
| 8 — Sandbox HTTP API | API loopback single-tenant, OpenAPI 3.0.4, supervisor via Unix socket, streaming, idempotência e limites | [Smoke privilegiado passou em KVM](phase-8-http-api.md#resultado-do-smoke-em-kvm) |
| 9 — TypeScript SDK | Cliente HTTP tipado, handles de sandbox, comandos, arquivos, erros, AbortSignal e testes | [Aprovado tecnicamente](phase-9-sdk.md); smoke SDK em KVM PASS |
| 10 — Cloudflare Access + R2 | Service Tokens, Tunnel, JWT/JWKS, principals, scopes, ownership; transfers grandes via R2; deploy plug-and-play | Implementado. Evidência em [cloudflare-access.md](cloudflare-access.md) e [r2-transfers.md](r2-transfers.md); pacote em [`deploy/`](../deploy/) |
| 11 — Next.js Integration | Consumo server-side do SDK para criar, executar, transferir arquivos e fechar sandboxes remotas | Em curso no consumidor externo (`ju-jail-console`) |
| 12 — Production Hardening | Crash recovery, reconciliação de órfãos, testes adversariais, exaustão, proteção contra abuso e observabilidade | Em curso. [Recuperação](phase-12-recovery.md), [carga concorrente](phase-12-load.md) e [pressão de disco](phase-12-disk.md) |
| 13 — Performance | Avaliação de snapshots, warm pools, latências de boot/comandos, memória e benchmarks de capacidade | Planejado, guiado por medições |

As fases ordenam a ampliação das capacidades. Os controles fundamentais
de segurança acompanham cada capacidade. Isolamento e limites necessários
para um boot ou execução segura precisam estar no contrato da respectiva
entrega, mesmo quando uma fase posterior amplie admission ou políticas.
A Fase 12 fortalece os controles existentes para operação em produção.
Autenticação e autorização são requisitos obrigatórios antes de expor a
Sandbox HTTP API remotamente ou atender múltiplos tenants. A Fase 10 mantém
o origin em loopback, protegido por Cloudflare Access e autorização local
no Runtime. O modo local sem autenticação é explícito e restrito a
desenvolvimento confiável.

## Fechamento da Fase 3

O commit `a764a99` contém a correção dos dois problemas de confiabilidade.
Stop repete cleanup pendente com identidade preservada e possui espera
limitada para o consumidor. Processo e recursos continuam sob ownership
quando Stop retorna antes da liberação. As evidências incluem reprodução
antes da correção, testes de regressão, race detector com 20 repetições e
gates aprovados. Os detalhes estão no contrato do
[supervisor](architecture.md#supervisão-do-jailer).

O PM aprovou a revisão e a integração privilegiada. O operador reportou
TestRealJailer PASS (0.03s), exit 0, com Firecracker e jailer oficiais
static PIE v1.17.0 e UID/GID 943. O perfil suportado e a evidência estão
na [documentação da Fase 3.3](firecracker-binary-compatibility.md).

## Validação da Fase 4

O [smoke privilegiado do primeiro boot](first-microvm-boot.md) passou em
3.78 s. A API do VMM ficou pronta em 27.7286 ms e a requisição InstanceStart
até o alvo multiusuário do systemd levou 1.228727678 s. Os tempos são
observações de uma execução. O smoke também confirmou rollback após
falha de integridade, reap, cleanup e integridade do ext4 base.

## Validação da Fase 5

O [orçamento único de Stop](first-microvm-boot.md#prazo-de-stop-e-ownership)
foi validado em smoke privilegiado de 3,37 s após a correção da Fase 4.1.
Os [limites de cgroups v2](resource-enforcement.md) e a
[admissão local, reservas e TTL](resource-admission.md) também passaram
em hardware real. A Fase 5.3 corrigiu a consistência de liberação.
Na repetição do smoke, TestRealFirstBoot passou em 7,90 s,
TestRealResourceAdmission em 53,35 s e a unidade retornou código zero.
O PM aceitou a infraestrutura.

## Fechamento da Fase 9

A Fase 9 está tecnicamente aprovada. `@ju-jail2/sdk` v0.1.0 passou nos
gates TypeScript (dez testes, typecheck, Biome, build, auditoria npm sem
vulnerabilidades) e na sincronização OpenAPI. `make check` e
`make integration` passaram. `TestRealLocalAPI` com o SDK real passou em
5,69 s; a unidade systemd terminou com `0/SUCCESS`. O smoke confirmou
execução, transferência de 30 MiB com SHA-256, cancelamento, cleanup e
reutilização da capacidade.
[Registro técnico](phase-9-sdk.md). O pacote permanece privado; publicação
npm fica fora desta entrega. A Fase 10 (integração Next.js) não começa
aqui.

## Fechamento da Fase 7.1 e direção do MVP

A Fase 7.1 está tecnicamente aprovada. `TestRealGuestFiles` passou
em 12,88 s e o unit systemd terminou com `0/SUCCESS` em 12,909 s.
O smoke confirmou script no workspace, conteúdo textual, binário e
vazio, isolamento entre duas microVMs e rejeição de arquivos,
permissões e tamanhos inválidos. A escrita atômica preservou o destino
quando o tmpfs atingiu `ENOSPC`. Reap, liberação das reservas,
reutilização dos dois IDs e integridade das duas imagens foram
verificados. [Registro técnico do smoke](guest-filesystem.md#resultado-do-smoke-privilegiado).

Os smokes da Fase 7.2 validaram o isolamento dos sockets por geração e o
networking opt-in. A Fase 7.3, a Sandbox HTTP API e o SDK TypeScript
foram entregues e validados em KVM.

## Fechamento da Fase 10

Access (JWT/JWKS, principals, scopes, ownership), Tunnel, transfers R2 e
o pacote [`deploy/`](../deploy/) plug-and-play estão implementados. A
evidência operacional está em [cloudflare-access.md](cloudflare-access.md)
e [r2-transfers.md](r2-transfers.md). Limites conhecidos do caminho
remoto (ex.: uploads grandes via edge) permanecem registrados nesses
docs. A integração Next.js segue na Fase 11, no consumidor externo.
