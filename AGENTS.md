# Políticas de engenharia do Ju-Jail

## Fonte canônica e escopo

Este repositório, em `/home/jurusysadmin/projetos/ju-jail/runner`, é a
fonte oficial do Runner. Execute comandos a partir desta raiz. O diretório
pai contém um bootstrap anterior e serve apenas como referência histórica.
Sua alteração ou remoção exige autorização explícita.

Leia o código, o estado do Git e os acordos de equipe antes de editar.
Preserve o module path e as alterações existentes. Implemente o escopo
autorizado, com documentação consistente com o comportamento observável.
Uma decisão específica do usuário prevalece sobre estas orientações.
Escale ambiguidades que mudem escopo, segurança ou ações irreversíveis.

## Produto e fronteiras arquiteturais

Ju-Jail is a lightweight sandbox runtime for isolated code execution using
Firecracker microVMs, with a TypeScript SDK for AI agent applications.

A direção do produto está em `docs/product.md`, a arquitetura em
`docs/architecture.md` e a sequência de entrega em `docs/roadmap.md`.
O runtime Go é responsável por sandboxes locais num host Linux com KVM,
seus recursos, processos, execução, arquivos, isolamento e cleanup.
A aplicação Next.js é um consumidor externo, local ou remoto, responsável
por LLMs, prompts, agentes, tool calling, memória, workflows e scheduling
da aplicação. O Runtime permanece independente de frameworks de IA.

A futura Sandbox HTTP API expõe operações de sandbox através de contratos
versionados. O SDK TypeScript oferece handles e operações de alto nível.
A complexidade de Firecracker, sockets Unix, PIDs, argumentos do jailer,
chroot, KVM, sincronização e protocolo de guest fica dentro do Runtime.

- A evolução funcional segue o roadmap e o alinhamento com o PM. O pivot
  documental preserva `cmd/runner` e os pacotes existentes.
- O escopo do produto exclui Control Plane próprio, orquestração distribuída,
  multi-host scheduling, scheduler de cluster, dashboard administrativo,
  Kubernetes e integrações LLM/providers ou de orquestração de agentes.
  Mensageria e bancos distribuídos dependem de requisitos concretos.
- Nas fases da API/SDK, prefira `net/http`, `encoding/json`, contextos,
  `slog` e OpenAPI 3. O Swagger 2.0 fixado continua sendo o contrato da
  API nativa do Firecracker dentro do cliente Go.
- Avalie TypeScript strict, fetch nativo, AbortSignal, geração de tipos
  OpenAPI, openapi-typescript/openapi-fetch, Vitest e pnpm quando a fase
  do SDK começar. Justifique cada dependência e evite `any` ou duplicação
  de modelos gerados. Preserve compatibilidade com Next.js no servidor
  e APIs Web suficientes para consumidores serverless.
- Credenciais do Runtime ficam no lado servidor. O Runtime aplica seus
  próprios limites, autenticação e autorização por ownership.
- Workloads são potencialmente não confiáveis. Cada capacidade de execução
  exige isolamento por sandbox, limites de CPU/memória/storage/lifetime,
  concorrência limitada, cancelamento, timeouts e I/O limitado. Rede fica
  desabilitada por padrão, com políticas explícitas quando habilitada.
- Requests de workloads executam no guest. Proteja diretórios e credenciais
  do host, devices e sockets internos, capabilities e isolamento entre
  sandboxes. Preserve a API Firecracker no transporte Unix interno.
- A vida da sandbox é independente da duração de HTTP ou função serverless.
  Defina ownership, expiração, timeout de comandos, desconexão e cleanup.
  O Runtime mantém recursos sob supervisão quando o consumidor desaparece.
- O futuro Guest Agent roda dentro da microVM, com handshake, comandos,
  argumentos, diretório, ambiente, saída, cancelamento e arquivos. Prefira
  virtio-vsock com protocolo tipado, versionado, restrito e limitado,
  preservando execução sem dependência de SSH ou conectividade IP.
- Incorpore controles fundamentais às funcionalidades correspondentes.
  Hardening de produção fortalece controles já presentes.

## Pesquisa e reutilização antes de implementar

Aplique esta política a cada implementação a partir da Fase 7.1 — Guest
Filesystem Operations. Ao resolver dúvidas de implementação, arquitetura,
contratos, kernel, concorrência, segurança ou recursos, consulte os oito
projetos da tabela para identificar soluções relevantes ao escopo.

| Projeto | Referência técnica |
| --- | --- |
| [Firecracker](https://github.com/firecracker-microvm/firecracker) | Virtualização, API, jailer, virtio, segurança e snapshots |
| [Firecracker Go SDK](https://github.com/firecracker-microvm/firecracker-go-sdk) | Cliente HTTP, configuração e lifecycle de microVMs |
| [E2B](https://github.com/e2b-dev/E2B) | Sandboxes, execução, SDK, filesystem e networking |
| [Flintlock](https://github.com/liquidmetal-dev/flintlock) | Provisionamento e lifecycle de microVMs |
| [Kata Containers](https://github.com/kata-containers/kata-containers) | Guest Agent, execução, isolamento e comunicação host-guest |
| [containerd/cgroups](https://github.com/containerd/cgroups) | Cgroups v2, limites, recursos e cleanup |
| [firecracker-containerd](https://github.com/firecracker-microvm/firecracker-containerd) | Execução em microVMs, armazenamento e lifecycle |
| [mdlayher/vsock](https://github.com/mdlayher/vsock) | AF_VSOCK, conexões, listeners, deadlines e descritores |

Nas referências pertinentes, examine o código-fonte, os testes, o
tratamento de erros e as issues e decisões arquiteturais relacionadas.
Compare os comportamentos com os requisitos do Ju-Jail e confira a
documentação oficial da versão utilizada. Use as fontes primárias
aplicáveis. [Documentação do Go](https://go.dev/doc/),
[Effective Go](https://go.dev/doc/effective_go),
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments),
[biblioteca padrão](https://pkg.go.dev/std),
[documentação do kernel Linux](https://docs.kernel.org/),
[Linux man-pages](https://man7.org/linux/man-pages/) e
[documentação do systemd](https://www.freedesktop.org/software/systemd/man/).
Aplique *A Philosophy of Software Design* conforme a seção de design.

Use como orientação, em ordem de preferência, os recursos nativos do
Firecracker, os do Linux, a biblioteca padrão do Go, as dependências
existentes, as bibliotecas externas maduras e especializadas e, por fim,
uma implementação própria justificada. Compare o custo total de
complexidade e manutenção. Reutilize, componha ou adapte conforme o
contrato e preserve o encapsulamento, o ownership e as invariantes do
lifecycle. Uma referência nova, por si só, não justifica refatoração.

Antes de incluir uma dependência externa, avalie adequação, manutenção,
licença, segurança, dependências transitivas, testes, compatibilidade com
o toolchain, Linux e Firecracker, custo de manutenção e impacto na
complexidade e nos contratos existentes. Projetos arquivados ou
descontinuados ainda podem servir de referência. Ao reutilizar código,
respeite licença e atribuição.

Justifique código próprio com um motivo concreto, como requisito não
atendido, complexidade desproporcional, descontinuação, incompatibilidade,
restrição de segurança ou isolamento, infraestrutura fora do escopo ou
uma solução comprovadamente menor e mais adequada. Se nenhuma alternativa
servir, registre a conclusão e prossiga.

| Área | Consultas em profundidade |
| --- | --- |
| Filesystem | E2B, Kata Containers, firecracker-containerd e `os.Root` |
| Networking | Firecracker, E2B, Flintlock, Kata Containers, firecracker-containerd, CNI, netlink e nftables |
| Sandbox HTTP API | API do E2B, `net/http` e ferramentas de OpenAPI |
| TypeScript SDK | [Vercel Sandbox e E2B](docs/sdk-developer-experience.md) para a experiência pública. Openapi-typescript, openapi-fetch e APIs Web nativas para implementação |
| Snapshots | Mecanismos nativos do Firecracker e padrões de snapshot e restauração nas referências |

Para decisões relevantes, registre de forma concisa os projetos
efetivamente consultados, arquivos e versões ou commits examinados,
soluções encontradas, alternativas, escolha e justificativa. Faça a
pesquisa autonomamente como parte do desenvolvimento, com esforço
proporcional à decisão e sem aprovação para escolhas rotineiras.

### Experiência pública do SDK

Antes de desenhar contratos públicos da Sandbox HTTP API ou do SDK,
consulte Vercel Sandbox e E2B como referências primárias de experiência
do desenvolvedor. Compare criação, execução, arquivos, imagens,
recursos, prazos, cancelamento, comandos em segundo plano, streaming,
portas, URLs HTTPS temporárias, snapshots, autenticação e lifecycle.
Use padrões familiares quando atendam aos casos de uso e às garantias
do Ju-Jail. Cada capacidade adicional precisa de uma necessidade do
produto. Preserve a implementação Go validada e o encapsulamento de um
runtime Firecracker self-hosted com uma superfície pública pequena.
Consulte a [comparação de referências](docs/sdk-developer-experience.md).

## Comentários

- Proibido comentário que só narra o código óbvio. Ao encontrar, apague
  na mesma edição. Mantenha apenas "porquê" não óbvio, godoc de API
  exportada e diretivas (`shellcheck`, `nolint`) justificadas. Arquivos
  `.env` não levam comentário narrativo.

## Go, tipos e dependências

- Use Go idiomático, composição e dependências explícitas. Prefira tipos
  concretos. Interfaces pequenas surgem no consumidor diante de uma
  necessidade real.
- Restrinja `any` e `map[string]any` a fronteiras justificadas e documentadas.
  Preserve campos opcionais, valores zero e campos obrigatórios conforme
  o contrato externo.
- Preserve a segurança de tipos. Use asserções verificadas e `errors.As`
  para extrair tipos de erro. Use `errors.Is` para identidade. Reflection
  exige necessidade demonstrada e justificativa local. Evite `unsafe` e
  conversões que contornem o sistema de tipos.
- Reutilize representações e lógica existentes. Cada pacote e helper
  deve ter responsabilidade concreta. Evite interfaces, factories,
  frameworks de DI, abstrações de lifecycle e pacotes genéricos especulativos.
- Dependências novas exigem justificativa técnica na entrega ou PR.
  Fixe versões, atualize os arquivos de módulos e verifique sua integridade.
  A ferramenta anti-slop permanece independente do runtime do Runner.
- Trate e contextualize erros com `%w`. Preserve causas e falhas de cleanup
  com `errors.Join` quando necessário. Pacotes internos retornam erros.
  `os.Exit` pertence ao entrypoint e ao harness de subprocessos de teste.
  Use `log/slog` para logging, com contexto e sem segredos.

## Software Design Principles

The project follows the design principles described in John Ousterhout's
*A Philosophy of Software Design*.

### Deep Modules

- Prefer deep modules with small, coherent interfaces and substantial internal functionality.
- Minimize the knowledge required by module consumers.
- Hide implementation details that callers do not need to understand.
- Prefer simple public interfaces over artificially simple implementations.
- Pull complexity into the module that owns the relevant knowledge.

### Information Hiding

- Do not expose internal process handles, synchronization primitives, transport details, or filesystem layouts unless required by the contract.
- Keep resource ownership and lifecycle invariants inside the responsible module.
- Avoid leaking implementation decisions across package boundaries.
- Do not expose low-level operations when a higher-level operation can safely manage the complete workflow.

### Complexity Management

- Do not fragment cohesive functions solely to satisfy complexity metrics.
- Do not introduce shallow wrappers that provide no meaningful abstraction.
- Do not create interfaces solely to forward calls.
- Do not eliminate duplication by introducing premature abstractions.
- Prefer cohesive implementations over excessive decomposition.
- Treat lint metrics as signals, not architectural objectives.

### Abstraction Layers

Each layer must provide a meaningful abstraction different from the layer below it.

- Firecracker Client owns transport and API contracts.
- Process Supervisor owns process lifecycle and jailer integration.
- Sandbox Manager owns sandbox and microVM lifecycle, provisioning, rollback, and resource coordination.
- Sandbox HTTP API exposes authenticated sandbox operations and versioned contracts.
- TypeScript SDK owns consumer handles, HTTP serialization, errors and cancellation.
- Guest Communication and Guest Agent own the restricted host-to-guest contract and in-guest execution.

Sandbox Manager, Sandbox HTTP API, SDK and Guest Agent describe future responsibilities
when their phases are authorized.

### Error Handling

- Define unnecessary error conditions out of existence when safe.
- Prefer idempotent cleanup and termination operations.
- Preserve meaningful errors and uncertain outcomes.
- Do not hide failures that require decisions from callers.

### Design Review

For every new module, evaluate:

1. What complexity does this module hide?
2. How much knowledge does its consumer require?
3. Is its public interface simpler than its implementation?
4. Does it leak implementation details?
5. Does it introduce unnecessary indirection?
6. Can callers use it correctly without understanding its internals?
7. Can the implementation evolve without changing its consumers?

Quality gates provide technical evidence for the design review.

## Processos, recursos e concorrência

- Todo processo iniciado tem dono, detecção de saída e exatamente um
  `Wait` para cada `Start` bem-sucedido. Preserve exit code e causas.
  O dono define a política de sinalização, reap e encerramento inesperado.
- Todo arquivo, socket, conexão, workspace ou outro recurso tem dono e
  liberação correspondente. Cleanup deve ser idempotente. Falhas parciais
  executam rollback das aquisições anteriores em ordem inversa.
- Valide configuração antes de adquirir recursos. Restrinja remoções ao
  workspace cuja identidade e ownership foram verificados. Trate symlinks,
  traversal e concorrência sobre caminhos como parte do contrato.
- Limite e justifique a concorrência. Cada goroutine tem encerramento
  definido e uma forma de aguardar seu resultado. Evite estado global
  mutável e recursos compartilhados sem sincronização.
- Receba `context.Context` explicitamente nas operações. Separe startup,
  vida do processo e shutdown, documentando a transferência de ownership.
  Cancelar startup após a entrega do processo deve respeitar esse contrato.
  Evite armazenar contextos e usar `context.Background` para ocultar
  cancelamento. Usos de `WithoutCancel` exigem uma razão local.
- Use canais, contextos e deadlines para sincronizar. Readiness pode usar
  polling com intervalo controlado e prazo explícito. Retries ilimitados
  e sleeps arbitrários para sincronização são proibidos.
- Operações concorrentes de encerramento devem compartilhar o reap e
  produzir resultados consistentes. Fechar conexões ociosas e cancelar
  requisições ativas têm mecanismos distintos.

## Segurança do host e Firecracker

- Execute binários e argumentos separadamente, com vetor de argumentos
  validado. Comandos de workloads e shell são proibidos no caminho de
  execução de processos do Runner.
- Operações privilegiadas devem ter fronteira mínima e revisável, com
  privilégios e requisitos documentados. Elevação, mudanças em devices,
  udev, capabilities ou configurações globais exigem autorização explícita.
- Preserve jailer, chroot, namespaces e seccomp. Documente o comportamento
  de cgroups da versão utilizada. Uma limitação de isolamento precisa ser
  resolvida ou escalada antes de prosseguir.
- Confira contratos na documentação da versão instalada. Registre
  referência imutável e checksum da especificação da API.
- A API Firecracker usa exclusivamente o Unix socket configurado,
  transporte privado, contextos, timeouts positivos e leitura limitada.
  Feche bodies e conexões ociosas. Proxies, redirects e fallback TCP são
  proibidos.
- Preserve erros HTTP, mensagens da API e causas. Uma falha de transporte
  após uma mutação pode deixar o resultado indeterminado. Respeite
  `ErrOutcomeUnknown` e evite replay automático de mutações.
- Distinga estados do processo, readiness da API, estado da microVM e
  readiness do guest. Declare cada evidência apenas após sua verificação.
  Estados necessários ao ciclo de vida devem ser explícitos.
- Caminhos do host e caminhos vistos no chroot têm contratos distintos.
  A identidade de um processo exige o handle supervisionado, além do PID.

## Testes e quality gates

- Escreva testes do comportamento observável, determinísticos, com recursos
  temporários e cleanup. Use subprocessos controlados e servidores HTTP
  sobre sockets Unix para testar as fronteiras reais.
- A suíte unitária roda sem root, KVM ou Firecracker instalado. Integrações
  com binários reais são opt-in e relatam seus requisitos e resultados.
  `SKIP` indica uma validação pendente.
- Preserve cobertura e assertions ao corrigir diagnósticos. Use go-cmp
  para comparações estruturais. `cmp.AllowUnexported` deve nomear um tipo
  concreto do projeto. Evite helpers genéricos e monkey patching.
- `make check` é obrigatório e deve bloquear em caso de falha. Execute
  também `go vet ./...`, shuffle sem cache e race detector sem cache nas
  mudanças de código. Execute os smoke tests aplicáveis ao escopo.
- Preserve anti-slop-go, golangci-lint, gofumpt, goimports, govulncheck,
  actionlint e os controles positivo e negativo do analisador.
  O anti-slop complementa os demais linters. A asserção insegura em
  `testdata/invalid` é uma exceção restrita ao controle negativo do analisador.
- Corrija diagnósticos sem enfraquecer regras. Uma exceção legítima exige
  justificativa local, regra identificada e menor escopo possível.
  Documente limites e obrigações de prova em vez de esconder problemas.
- Falhas de rede ou ferramentas indisponíveis mantêm o gate bloqueado.
  Relate resultados reais, incluindo diferenças entre validação local,
  CI remoto e integração com o host.

## Fluxo de desenvolvimento

Use `docs/roadmap.md` para priorizar o próximo trabalho.

1. Defina o objetivo e os critérios de aceitação.
2. Inspecione o código e os contratos vigentes e pesquise alternativas conforme a política acima.
3. Implemente dentro do escopo autorizado.
4. Execute testes e quality gates.
5. Obtenha revisão independente de alguém distinto do autor.
6. Execute a integração real quando aplicável. Operações privilegiadas
   exigem autorização explícita.
7. Apresente resultados, evidências e limitações.
8. Aguarde autorização explícita para commit, push ou publicação.

## Sessões paralelas

Inspecione alterações e commits antes de cada etapa de escrita ou publicação.
Quando houver sessões paralelas, use worktrees ou branches dedicadas e
delimite os arquivos sob responsabilidade de cada sessão. Preserve mudanças
concorrentes e integre-as por revisão explícita. Reexecute as verificações
afetadas após integrar alterações. Conflitos de ownership ou sobreposição
de edições precisam ser resolvidos antes de sobrescrever arquivos.
