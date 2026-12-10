# Roadmap do Ju-Jail

A direção aprovada é um sandbox runtime local em Go/Linux/KVM, consumido
por aplicações TypeScript através de uma Sandbox HTTP API e de um SDK.
A descrição do produto está em [product.md](product.md), e as fronteiras
técnicas estão na [arquitetura](architecture.md).

## Estado da entrega

Implementado significa que há código no checkout. Delivered significa
que uma história foi entregue e aguarda a decisão do PM. Planejado indica
trabalho futuro. Publicação de um commit e aprovação de gates não alteram
automaticamente o estado da história.

O levantamento do backlog local encontrou duas chores de políticas e
design aceitas. As histórias de doctor, CLI, cliente Firecracker, supervisor
e correções do supervisor permanecem em delivered. A aprovação técnica da
Fase 2.1 está registrada no histórico do cliente. O pivot preserva esses
estados e as evidências anteriores.

| Fase | Entrega | Estado e próximo marco |
| --- | --- | --- |
| 0 — Foundation & CI | Go, configuração, logging, graceful shutdown e quality gates | Implementado. Políticas e documentação consolidadas |
| 1 — Host Capabilities | Linux/arquitetura, CPU/memória, KVM ioctl API 12, TUN, cgroups v2, binários e doctor texto/JSON | Implementado. Histórias de doctor/CLI em delivered, com validação real do host registrada |
| 2 — Firecracker API Client | Cliente tipado por socket Unix, Swagger 1.17.0 fixado, erros e resultados indeterminados | Implementado, com integração real. História delivered e aprovação técnica da Fase 2.1 registrada |
| 3 — Process Supervisor & Jailer | Startup, readiness, sinais, reap, workspace e rollback | Implementado. Supervisor e Fase 3.2 em delivered. Revisão independente e smoke privilegiado pendentes |
| 4 — MicroVM Lifecycle | Ciclo de vida interno da sandbox, primeiro boot real, kernel/rootfs, rollback, shutdown e cleanup | Planejado, após concluir as pendências da Fase 3 |
| 5 — Resource Management | Admission de CPU/memória, limites de recursos, lifetime, concorrência limitada e cgroups v2 | Planejado |
| 6 — Guest Agent & Vsock | Guest readiness, protocolo tipado/versionado/limitado, execução de comandos, cancelamento e saída | Planejado |
| 7 — Filesystem & Network Isolation | Leitura/escrita, storage por sandbox, quotas, isolamento de rede e políticas explícitas | Planejado |
| 8 — Sandbox HTTP API | API versionada, OpenAPI 3, autenticação, autorização, ownership, validação e timeouts | Planejado |
| 9 — TypeScript SDK | Cliente HTTP tipado, handles de sandbox, comandos, arquivos, erros, AbortSignal e testes | Planejado |
| 10 — Next.js Integration | Exemplos servidor de criação, tool integration externa, Python/JavaScript, arquivos e cleanup | Planejado |
| 11 — Production Hardening | Crash recovery, reconciliação de órfãos, testes adversariais, exaustão, proteção contra abuso e observabilidade | Planejado |
| 12 — Performance | Avaliação de snapshots, warm pools, latências de boot/comandos, memória e benchmarks de capacidade | Planejado, guiado por medições |

As fases ordenam a ampliação das capacidades. Os controles fundamentais
de segurança acompanham cada capacidade. Isolamento e limites necessários
para um boot ou execução segura precisam estar no contrato da respectiva
entrega, mesmo quando uma fase posterior amplie admission ou políticas.
A Fase 11 fortalece os controles existentes para operação em produção.

## Fechamento da Fase 3

O commit `a764a99` contém a correção dos dois problemas de confiabilidade.
Stop repete cleanup pendente com identidade preservada e possui espera
limitada para o consumidor. Processo e recursos continuam sob ownership
quando Stop retorna antes da liberação. As evidências incluem reprodução
antes da correção, testes de regressão, race detector com 20 repetições e
gates aprovados. Os detalhes estão no contrato do
[supervisor](architecture.md#supervisão-do-jailer).

A revisão independente continua pendente no backlog. O smoke com jailer
real retornou SKIP por falta de privilégios e precisa de execução numa
sessão administrativa autorizada. Essa pendência deve ser concluída antes
de avançar para o boot real.

## Próximo recorte para planejamento

Preparar uma história pequena de primeiro boot real que reutilize supervisor
e cliente Firecracker, defina kernel/rootfs confiáveis, evidência de guest
iniciado e rollback/encerramento. Os critérios deverão distinguir processo
ativo, API pronta e guest pronto. A futura camada Sandbox Manager deverá
coordenar esse fluxo e preservar erros indeterminados.

A história preliminar “Validar primeiro boot real de uma sandbox local”
foi registrada no icebox com estimativa de 5 pontos, sujeita a reavaliação
no alinhamento. Ela está unstarted e bloqueada pelas pendências acima.
Esse recorte ainda exige alinhamento do PM antes de código. A tarefa do
pivot deixa o primeiro boot e todas as fases seguintes em planejamento.

## Ajuste do backlog

Nenhuma história existente de Control Plane ou distribuição entre hosts
foi encontrada na inspeção. As histórias delivered e as evidências foram
preservadas. A chore deste pivot registra produto, responsabilidades e
sequenciamento. O roadmap orienta a decomposição posterior em histórias
de até 8 pontos, com bugs e chores sem estimativa.

O escopo futuro exclui Control Plane próprio, scheduler de cluster,
multi-host scheduling, orquestração distribuída, dashboard próprio,
Kubernetes, providers de IA e orquestração de agentes. Se uma história
nova introduzir essas responsabilidades, revise o escopo com o PM antes
de iniciá-la.
