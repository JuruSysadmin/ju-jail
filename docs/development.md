# Desenvolvimento do Ju-Jail Runtime

## Raiz do projeto

Execute os comandos em `/home/jurusysadmin/projetos/ju-jail/runner`.
Este diretório contém o módulo, o Makefile, o CI e a documentação atuais.
O bootstrap no diretório pai é histórico. As políticas de contribuição
estão no [AGENTS.md](../AGENTS.md) e os contratos implementados estão na
[arquitetura](architecture.md).

## Escopo e direção

O Runtime Go mantém os módulos, CLI e quality gates existentes. O produto
é consumido por uma aplicação Next.js externa através da Sandbox HTTP API
e do SDK TypeScript ([ju-jail-sdk](https://github.com/JuruSysadmin/ju-jail-sdk)). O estado e as pendências de revisão estão no
[roadmap](roadmap.md), e a separação de responsabilidades está na
[descrição do produto](product.md).

`cmd/runner` continua sendo o entrypoint. A API HTTP local e o Guest Agent
estão implementados. O SDK `@ju-jail2/sdk` v0.2.0 usa TypeScript strict,
fetch/`node:http`, AbortSignal, `node:test`, Biome e tipos gerados do
OpenAPI 3.0.4. O consumidor Next.js usa o SDK no servidor; a API local
aplica Cloudflare Access para chamadas remotas e permanece em loopback; o
modo local sem autenticação precisa ser explicitamente selecionado. O
frontend verifica o JWT e o supervisor autoriza principal, scopes e
ownership. As dependências e os comandos atuais permanecem definidos nas
tabelas abaixo. A especificação
Swagger 2.0 do Firecracker é uma fronteira interna distinta do contrato
OpenAPI 3 da Sandbox HTTP API.

## Toolchain e versões

| Componente | Versão | Fonte da versão |
| --- | --- | --- |
| Go | 1.27.5 | `go.mod` e `tools/go.mod` |
| golangci-lint | v2.16.0 | Makefile e workflow |
| anti-slop-go standalone | v1.5.0 | Makefile |
| goimports, módulo x/tools | v0.54.0 | `tools/go.mod` |
| gofumpt | v0.12.0 | `tools/go.mod` |
| govulncheck, módulo x/vuln | v1.11.0 | `tools/go.mod` |
| actionlint | v1.7.12 | `tools/go.mod` |
| x/sys | v0.51.0 | `go.mod`, chamadas de infraestrutura Linux |
| golang-jwt/jwt/v5 | v5.4.0 | Verificação JWT RS256 e claims registrados |
| MicahParks/keyfunc/v3 | v3.9.2 | JWKS cache, rotação e refresh de `kid` desconhecido |
| go-cmp | v0.7.0 | `go.mod`, comparações nos testes |
| Firecracker e jailer | v1.17.0 | contrato de integração documentado |

O módulo `runner/tools` mantém as ferramentas com diretivas `tool` e
checksums próprios. O anti-slop é executado com versão explícita via
`go run`. O golangci-lint é um binário externo. Dependências das ferramentas
estão isoladas do módulo de aplicação. Use uma instalação completa do
Go 1.27.5 e confirme `go version` e `go env GOROOT` antes da execução.

## Instalação das ferramentas

Na raiz canônica, `mise.toml` fixa Go 1.27.5 e dá prioridade ao toolchain
do projeto no PATH. Em terminais com o mise ativado, a seleção acontece
ao entrar no diretório. Em shells sem ativação, use `mise exec -- make check`.
Com instalação manual, selecione o diretório `bin` do Go 1.27.5 e remova
um `GOROOT` herdado de outra instalação.

```bash
mise install go@1.27.5
export GOTOOLCHAIN=local
go version
go tool compile -V
go env GOROOT GOTOOLDIR
go mod download
go mod verify
go mod download -modfile=tools/go.mod
go mod verify -modfile=tools/go.mod
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
export PATH="$(go env GOPATH)/bin:$PATH"
golangci-lint version
go tool -modfile=tools/go.mod gofumpt -version
go tool -modfile=tools/go.mod actionlint -version
go run github.com/JacobJNilsson/anti-slop-go/cmd/antislop@v1.5.0 -help
```

O fluxo de instalação do golangci-lint reproduz o comando do CI. Os
comandos `go tool -modfile=tools/go.mod` resolvem as versões das ferramentas
no módulo separado. O Makefile define `GOTOOLCHAIN=local`, portanto o Go
selecionado precisa satisfazer a versão do módulo.

Quando o executável e o compilador reportarem versões diferentes,
confira `type -a go`, `go env GOROOT GOTOOLDIR` e `mise ls --current go`.
Um `GOROOT` herdado direciona o executável à biblioteca padrão e ao
compilador daquela instalação. Corrija a seleção antes de avaliar o cache.

Downloads de módulos e do anti-slop precisam de acesso ao proxy Go e à
verificação de checksums, ou de um cache íntegro previamente preenchido.
O govulncheck consulta a base de vulnerabilidades. Indisponibilidade desses
serviços deve aparecer como bloqueio no relatório do gate.

Atualizações precisam revisar compatibilidade, versões fixadas e arquivos
de checksum. Para alterar uma ferramenta do módulo `tools`, use
`go get -modfile=tools/go.mod pacote@versão` e revise o diff do módulo.
Versões do golangci-lint e do anti-slop também devem ser atualizadas no
Makefile, no CI quando aplicável e nesta documentação. O CI usa versões
explícitas, sem `@latest`.

## Fluxo local

Formate os arquivos alterados e execute as verificações a partir desta raiz:

```bash
go tool -modfile=tools/go.mod goimports -w cmd internal testdata
go tool -modfile=tools/go.mod gofumpt -w cmd internal testdata
go vet ./...
go test -shuffle=on -count=1 ./...
go test -race -count=1 ./...
make antislop
make security
make check
go build -trimpath -o bin/runner ./cmd/runner
GOOS=darwin GOARCH=arm64 go build ./...
```

Em checkout compartilhado, restrinja a formatação aos arquivos sob sua
responsabilidade. A compilação cruzada verifica compilabilidade. Testes
de comportamento devem rodar na plataforma correspondente.

| Target existente | Comportamento |
| --- | --- |
| `make test` | `go test -race ./...`, com cache padrão do Go |
| `make format-check` | Confere gofumpt e goimports sem reescrever arquivos |
| `make lint` | Confere versão e configuração, executa golangci-lint |
| `make antislop` | Analisa projeto e controles positivo e negativo |
| `make vuln` / `make security` | Executa govulncheck |
| `make actions` | Valida workflows com actionlint |
| `make check` | Testes, formatação, lint, anti-slop, vulnerabilidades e Actions |
| `make integration` | Integração opt-in do cliente com Firecracker real |

O diagnóstico emitido para `testdata/invalid` faz parte do controle negativo
do anti-slop. O target exige a rejeição pelo diagnóstico esperado. A análise
do projeto e do controle positivo deve terminar com sucesso.

A configuração efetiva de lint está em `.golangci.yml`. Ela cobre correção,
complexidade, concorrência, segurança e as políticas de tipos e logging.
Exceções específicas ficam junto ao código com justificativa. Cada falha
de um target interrompe o gate. O relatório deve identificar qual comando
falhou e se a causa é código, ambiente ou acesso à rede.

## Runtime e integrações

`bin/runner` inicia o serviço. SIGINT e SIGTERM cancelam seu contexto.
`bin/runner doctor` e `bin/runner doctor --json` verificam o host.
`bin/runner doctor --help` mostra a ajuda. A configuração tipada e os
códigos de saída estão no [README](../README.md).

Os testes unitários usam arquivos temporários, subprocessos controlados
e HTTP real sobre sockets Unix. Funcionam sem root, KVM ou VMM instalado.
A suíte com `-tags=integration` usa o binário Firecracker instalado e tem
pré-requisitos próprios. Confira os testes e os limites na arquitetura
antes de executá-la.

O perfil suportado em desenvolvimento e produção usa os binários oficiais
static PIE da mesma versão em `/opt/ju-jail/firecracker/v1.17.0/`, em
diretórios protegidos por root. Use o
[procedimento versionado](firecracker-binary-compatibility.md) para instalar,
verificar e apontar o smoke aos executáveis. O pacote do sistema permanece
disponível em `/usr/bin`.

O smoke do supervisor é uma integração separada.

```bash
go test -tags=jailer_integration -run '^TestRealJailer$' -count=1 -v ./internal/jailer
```

Ele exige uma sessão administrativa previamente autorizada, host Linux
compatível e as variáveis `JU_JAIL_SMOKE_UID` e `JU_JAIL_SMOKE_GID` definidas
para uma identidade dedicada. Um SKIP deixa a integração pendente. O fluxo
de privilégios e o layout estão documentados na arquitetura.

## CI e revisão

O workflow `Runner CI` executa em push, pull request e disparo manual.
Usa Ubuntu 24.04, permissões de leitura, timeout de 15 minutos e cancelamento
de execuções anteriores da mesma referência. O cache considera `go.sum`
e `tools/go.sum`. Instala golangci-lint v2.16.0, roda `make check` e compila
`bin/runner` com `-trimpath`. As Actions atuais estão fixadas por tag
versionada. Os testes de integração opt-in ficam fora desse job.

Dependabot propõe atualizações semanais de módulos e Actions. Revise cada
atualização e seus gates antes de integrar. Validação local de actionlint
confere o workflow, enquanto o resultado remoto depende da execução do CI.

Use o [roadmap](roadmap.md) para escolher a próxima tarefa. Defina o
objetivo e os critérios, inspecione o código, implemente e execute testes
e quality gates. Em seguida, obtenha revisão independente, execute a
integração real quando aplicável e apresente as evidências e limitações.
Commits e pushes exigem autorização explícita. Sessões paralelas usam
worktrees ou branches dedicadas e integram alterações após revisão.

O histórico administrativo anterior foi arquivado localmente em
`.project-history/`, fora do Git. As evidências técnicas ficam em `docs/`.
