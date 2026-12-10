# Runner

Runner de microVMs em Go para Linux com KVM/Firecracker. O binário oferece
diagnóstico do host e um serviço com configuração validada, logging
estruturado e encerramento por sinal. O cliente interno da Fase 2 está
disponível para integração futura ao ciclo de vida das microVMs.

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

- Go **1.27.4**, fixado em `go.mod`.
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
