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
| 6 — Guest Agent & Vsock | Guest readiness, protocolo tipado e limitado, execução de comandos | Transporte e readiness da Fase 6.1 validados em [smoke privilegiado](guest-agent-vsock.md#resultado-do-smoke-privilegiado). Execução de comandos planejada para a 6.2 |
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

## Próximo trabalho

A [Fase 6.1](guest-agent-vsock.md) cobre o Guest Agent, transporte e
readiness via virtio-vsock. A validação real deve comprovar handshake,
rollback e liberação dos recursos. Execução de comandos pertence
à Fase 6.2 e requer autorização separada.
