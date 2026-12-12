# Ju-Jail

A lightweight Firecracker-based sandbox runtime for isolated code execution,
with a TypeScript SDK for AI agent applications.

O Ju-Jail evolui para oferecer sandboxes em microVMs num host Linux com
KVM. Uma aplicação Next.js/TypeScript poderá consumir a API HTTP local
através de um SDK de alto nível. Agentes, LLMs, prompts e
orquestração da aplicação pertencem ao consumidor externo.

O produto reúne Ju-Jail Runtime em Go, Sandbox HTTP API, TypeScript SDK e
Guest Agent. A execução de comandos, as operações de arquivos no guest, o
networking opt-in, a API HTTP local e o SDK TypeScript passaram em smokes
no host. O binário atual mantém o nome `runner` e sua CLI.

## Estado atual

| Estado | Componentes e evidências |
| --- | --- |
| Implementado | Fundação Go, configuração tipada, logging, encerramento por sinal e quality gates |
| Implementado | Doctor texto/JSON e inspeção real de KVM API 12, TUN, cgroups v2 e executáveis |
| Implementado | Cliente Firecracker v1.17.0, contratos Swagger fixados e testes reais da API |
| Aprovado tecnicamente | Supervisor do jailer, cleanup recuperável, Stop limitado e smoke privilegiado com os binários oficiais static PIE v1.17.0 |
| Validado no host | Sandbox Manager e primeiro boot real de Ubuntu 24.04 via jailer, com userspace observado no console, reap e cleanup |
| Implementado, smoke privilegiado passou | Limites por sandbox de CPU, memória, swap e tarefas no host via cgroups v2 |
| Implementado, smoke privilegiado passou | [Admissão local, reservas e TTL por sandbox](docs/resource-admission.md) |
| Implementado, smoke privilegiado passou | [Guest Agent e readiness via virtio-vsock](docs/guest-agent-vsock.md) |
| Aprovado tecnicamente | [Execução limitada no guest](docs/guest-agent-vsock.md#resultado-do-smoke-privilegiado-da-fase-62) e [Fase 7.1, arquivos via virtio-vsock](docs/guest-filesystem.md#resultado-do-smoke-privilegiado) |
| Validado em KVM | [Isolamento dos sockets por geração e networking opt-in](docs/guest-networking.md#resultado-dos-smokes-em-kvm) |
| Validado em KVM | [Streaming de arquivos e quota do workspace](docs/guest-streaming.md#resultado-dos-smokes-em-kvm) |
| Validado em KVM | [Sandbox HTTP API local](docs/phase-8-http-api.md#resultado-do-smoke-em-kvm), com [OpenAPI 3.0.4](docs/openapi.yaml) |
| Aprovado tecnicamente | [TypeScript SDK `@ju-jail2/sdk` v0.1.0](docs/phase-9-sdk.md); smoke SDK em KVM PASS |
| Implementado | [Cloudflare Access + Tunnel + R2 transfers](docs/cloudflare-access.md); deploy portável em [`deploy/`](deploy/) |
| Em curso | Integração Next.js (Fase 11) no consumidor externo |

O fluxo de desenvolvimento e revisão está em [docs/development.md](docs/development.md). A correção de
confiabilidade do supervisor está no commit `a764a99`. A direção e o
estado detalhado estão na
[descrição do produto](docs/product.md) e no [roadmap](docs/roadmap.md).

### Aprovação técnica da Fase 7.1

`TestRealGuestFiles` passou em 12,88 s no host KVM. O unit systemd
terminou com `0/SUCCESS` em 12,909 s. O smoke verificou transferências
textuais, binárias e vazias, execução de script no workspace e
isolamento entre duas microVMs. Verificou a rejeição de arquivos,
permissões e tamanhos inválidos e a preservação do destino em
`ENOSPC` na escrita atômica. Reap, devolução das reservas, reutilização
dos dois IDs e integridade das imagens base e derivada também foram
confirmados. [Evidências do smoke](docs/guest-filesystem.md#resultado-do-smoke-privilegiado).

## Arquitetura pretendida

A Sandbox HTTP API receberá operações de criar, inspecionar e fechar
sandboxes, executar comandos e ler/escrever arquivos. O Sandbox Manager
coordenará recursos, supervisor e cliente Firecracker. A comunicação com
o Guest Agent será preferencialmente virtio-vsock. O Runtime manterá o
ownership dos recursos mesmo quando uma requisição termine ou o consumidor
desconecte. A aplicação Next.js poderá executar localmente ou remotamente,
sem vínculo a um provedor específico.

Os diagramas, responsabilidades e contratos estão na
[arquitetura](docs/architecture.md). O cliente TypeScript vive no
repositório [ju-jail-sdk](https://github.com/JuruSysadmin/ju-jail-sdk)
(`@ju-jail2/sdk` no npm); o site está em
[ju-jail-sdk-site](https://github.com/JuruSysadmin/ju-jail-sdk-site)
(https://sdk.infrapilot.lat/). A experiência de referência permanece em
[docs/sdk-developer-experience.md](docs/sdk-developer-experience.md).

## Segurança

Workloads serão tratados como código potencialmente não confiável.
O Runtime deverá aplicar rede desabilitada por padrão, políticas explícitas,
isolamento de filesystem, limites de CPU/memória/storage, lifetime, timeouts,
cancelamento e limites de saída e de requests/responses. A futura API será
autenticada e autorizada por ownership da sandbox. Credenciais do Runtime
pertencem ao código servidor do consumidor Next.js.

Os módulos atuais protegem o socket Unix, os processos e o workspace
supervisionados. Os controles de execução de workloads serão incorporados
às respectivas fases. O [modelo de segurança](docs/product.md#ownership-e-segurança)
define as obrigações para cada ampliação de capacidade.

## Uso

```bash
go run ./cmd/runner
```

Eventos estruturados vão para stderr. O processo bloqueia até SIGINT ou
SIGTERM, que cancelam o contexto e encerram com código 0.

| Configuração | Valores | Padrão |
|---|---|---|
| RUNNER_LOG_LEVEL | debug, info, warn, error | info |
| RUNNER_LOG_FORMAT | text, json | text |
| RUNNER_SHUTDOWN_TIMEOUT | duração positiva Go | 10s |

## Desenvolvimento

O fluxo local e a instalação das ferramentas estão no
[guia de desenvolvimento](docs/development.md). As regras de contribuição
estão no [AGENTS.md](AGENTS.md).

- Go **1.27.5**, fixado em `go.mod`.
- Ferramentas pinadas em `tools/go.mod` (`go tool -modfile=tools/go.mod`);
  o golangci-lint **v2.16.0** segue o comando fixado em
  `.github/workflows/ci.yml`.
- `make check` roda todos os gates: testes com race detector,
  gofumpt/goimports, golangci-lint, anti-slop-go (projeto e pacotes de
  controle; o negativo exige diagnóstico na linha da asserção), govulncheck
  (requer base Go atualizada) e actionlint.

Este diretório é a raiz do repositório publicado, para o GitHub descobrir o
workflow e o Dependabot. A avaliação futura do plugin do anti-slop
(golangci-lint customizado) compilará a combinação própria; a execução
standalone atual evita acoplar o bootstrap a ela.

## Licença

<p align="center">
  <img src="assets/jurunense-logo.png" alt="Jurunense" width="120">
</p>

Apache-2.0 — veja [LICENSE](LICENSE). Permite uso, cópia, modificação e
distribuição, inclusive comercial e na operação de serviços próprios,
mantidos o aviso de copyright e esta licença; inclui proteção de patentes e
não exige a abertura do código derivado. A versão do logo em ANSI colorido
está em [logo.ansi](logo.ansi) (`cat logo.ansi` no terminal).

## Diagnóstico do host

Compile com `go build -o bin/runner ./cmd/runner` e execute o diagnóstico
com a mesma identidade e no mesmo ambiente previstos para o serviço.

- `bin/runner` inicia o serviço.
- `bin/runner doctor` escreve o relatório textual em stdout.
- `bin/runner doctor --json` escreve um objeto JSON em stdout, inclusive
  quando um pré-requisito falha. O campo `ok` indica o resultado geral.
  O array `checks` traz cada verificação na mesma ordem da saída textual,
  com os campos `name`, `ok` e `detail`.
- `bin/runner doctor --help` escreve a ajuda em stdout e dispensa as sondagens.

Erros são enviados para stderr. Os códigos de saída do doctor são:

| Código | Significado |
| --- | --- |
| 0 | Pré-requisitos satisfeitos ou ajuda solicitada |
| 1 | Pré-requisito ausente ou erro operacional |
| 2 | Argumentos inválidos |

O doctor verifica Linux amd64 ou arm64, informa as CPUs lógicas disponíveis
ao processo e a memória física total, abre `/dev/kvm` em leitura e escrita
e exige a versão 12 de `KVM_GET_API_VERSION`. Também confirma o tipo da
montagem em `/sys/fs/cgroup`, tenta abrir `/dev/net/tun` em leitura e
escrita e localiza `firecracker` e `jailer` no `PATH`.
CPU e memória são informativas. A montagem verificada indica a presença
de cgroups v2. A sondagem de TUN cobre acesso ao dispositivo. Os
executáveis são localizados sem serem iniciados. O diagnóstico consulta a
API KVM sem criar VMs, abre o TUN sem criar interfaces e verifica a montagem
de cgroups v2 sem testar permissões para criar ou configurar cgroups.

`golang.org/x/sys/unix` fornece os wrappers Linux para a consulta de
memória, a inspeção do filesystem de cgroups e o ioctl de KVM.

## Cliente da API Firecracker

A Fase 2 implementa um cliente HTTP tipado para Firecracker v1.17.0 sobre
um socket Unix existente. Ele cobre consulta de instância e versão,
configuração de máquina, boot e drive, e chamadas de start, pause, resume e
Ctrl+Alt+Del. O Runner ainda não provisiona nem inicia microVMs pelo serviço.

A documentação de arquitetura registra o Swagger fixado por commit e
checksum, o ciclo de vida das conexões, timeouts, erros e estratégia de
testes. [Arquitetura](docs/architecture.md)

Testes de integração opt-in contra o binário Firecracker v1.17.0 instalado
(sem jailer nem boot de guest) rodam com `make integration`.

## Supervisor do jailer

O pacote Linux `internal/jailer` inicia um jailer em primeiro plano, confirma
a versão da API no socket privado e supervisiona o processo até o reap e a
limpeza do workspace. A interface é interna. O serviço e o doctor mantêm
seus comandos existentes. O procedimento de smoke privilegiado está na
[documentação de arquitetura](docs/architecture.md#supervisão-do-jailer).


## Roadmap

A sequência aprovada é fundação e CI → host capabilities → cliente
Firecracker → supervisor/jailer → lifecycle e primeiro boot → recursos →
Guest Agent/vsock → filesystem → isolamento e conectividade de rede →
Sandbox HTTP API → TypeScript SDK → Next.js → hardening → performance.

A [validação privilegiada do primeiro boot](docs/first-microvm-boot.md)
passou no host de integração. O resultado cobre o perfil controlado
de boot. A execução de workloads não confiáveis em produção permanece
fora desse perfil.
O [roadmap detalhado](docs/roadmap.md) registra as
responsabilidades e as pendências de cada fase.
