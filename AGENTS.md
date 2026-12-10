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

## Go, tipos e dependências

- Use Go idiomático, biblioteca padrão primeiro, composição e dependências
  explícitas. Prefira tipos concretos. Interfaces pequenas surgem no
  consumidor diante de uma necessidade real.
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

## Revisão, backlog e controle de versão

O projeto usa agilemarkdown em modo `coached`, com dados locais conforme
o `.gitignore`. Leia `am team-agreements` em cada sessão. Acordos são
orientações negociáveis. Ao apontar um conflito, cite a linha do acordo,
identifique o momento e ofereça uma escolha. O PM pode sobrepor o acordo
com uma razão. Depois de três overrides consecutivos, proponha registrar o padrão em `learnings.md`.

- Consulte e atualize backlog via MCP do `am`, ou CLI correspondente.
  Antes de alterar status ou estimativa, execute `coach_check` ou
  `am coach-check`. Confira possíveis efeitos de commit/push dos rituais.
- Antes de codificar uma feature, leia a história, execute `am align`,
  apresente o entendimento e obtenha confirmação do PM.
- Features têm no máximo 8 pontos. Trabalho maior deve ser decomposto em
  histórias. Bugs e chores ficam sem estimativa. Bugs entram no topo da
  prioridade. Avise se a iteração superar a velocidade histórica.
- Ao recusar uma ação por regra, informe a regra e um próximo passo
  concreto.
- Releases são marcadores de data. Histórias seguem até `delivered`.
  Em modo coached, o PM decide aceitação ou rejeição após revisar.
  Registre rejeições com motivo via `reject_item` ou `am reject`.
- A revisão independente cabe ao PM ou revisor distinto do autor e deve
  considerar diff, contratos, segurança, testes e limitações. Gates verdes
  fornecem evidência técnica para a revisão.
- Modo autônomo exige decisão explícita do usuário. Nesse modo, registre
  a razão de cada autoaceitação no journal com `--note`.
- Commit, push e publicação exigem autorização explícita. Revise o diff
  e evite incluir alterações alheias. Preserve arquivos do diretório pai.
  Relate qualquer efeito de versionamento inesperado.

## Sessões paralelas

Inspecione alterações e commits antes de cada etapa de escrita ou publicação.
Quando houver sessões paralelas, use worktrees ou branches dedicadas e
delimite os arquivos sob responsabilidade de cada sessão. Preserve mudanças
concorrentes e integre-as por revisão explícita. Reexecute as verificações
afetadas após integrar alterações. Conflitos de ownership ou sobreposição
de edições precisam ser resolvidos antes de sobrescrever arquivos.
