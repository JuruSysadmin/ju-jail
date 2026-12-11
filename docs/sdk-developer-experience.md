# Referências de experiência do SDK

Vercel Sandbox e E2B são as referências primárias para o fluxo público
do Ju-Jail. A comparação abaixo orienta os contratos da Sandbox HTTP API
e do SDK TypeScript. A implementação atende consumidores Node.js no
mesmo host que o Runtime. [Vercel Sandbox](https://vercel.com/docs/sandbox),
[exemplos](https://vercel.com/docs/sandbox/examples),
[SDK](https://vercel.com/docs/sandbox/sdk) e [E2B](https://github.com/e2b-dev/E2B).

## Contratos observados

A referência Vercel é a documentação pública. A referência E2B usa o
SDK TypeScript no commit `2a6afdcb96a522c57da8598f0e564f348af7cf79`.

| Área | Vercel Sandbox | E2B |
| --- | --- | --- |
| Criação | `Sandbox.create` retorna um handle pronto para operar. [Criação e prontidão](https://vercel.com/changelog/sandbox-create-waits-until-ready) | `Sandbox.create` aceita opções ou um template identificado por nome ou ID e retorna um handle. [SDK](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/index.ts#L280) |
| Execução | `runCommand` aceita executável e vetor de argumentos e expõe resultado e código de saída. [Exemplo de execução](https://vercel.com/docs/sandbox/examples/create-a-sandbox-and-run-code) | `commands.run` aceita um comando interpretado pelo shell e normalmente aguarda a conclusão. [Implementação](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/commands/index.ts#L445) |
| Arquivos | `writeFiles` aceita texto ou bytes em lote. A leitura oferece buffer e stream. [Arquivos e artefatos](https://vercel.com/docs/sandbox/examples/prepare-files-and-download-artifacts) | `files.read` oferece texto, bytes, blob e stream. `files.write` aceita conteúdo textual e binário. [Filesystem](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/filesystem/index.ts#L405) |
| Imagens de runtime | Seleção de imagem gerenciada ou OCI no registro da Vercel, com tags e digests. [Imagens](https://vercel.com/docs/sandbox/concepts/images) | O template nomeado ou seu ID define o ambiente inicial. [Criação por template](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/index.ts#L286) |
| Recursos | `resources.vcpus` controla a alocação, com memória proporcional aos vCPUs. [SDK TypeScript](https://vercel.com/docs/sandbox/sdk/javascript) | `cpuCount` e `memoryMB` podem ser solicitados dentro dos limites do template, incluindo templates de tamanho fixo. [Opções](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/sandboxApi.ts#L859) |
| Prazos e cancelamento | Timeout da sessão extensível e `AbortSignal` em operações, inclusive ao aguardar ou acompanhar um comando. [Tarefas longas](https://vercel.com/docs/sandbox/examples/execute-long-running-tasks), [SDK TypeScript](https://vercel.com/docs/sandbox/sdk/javascript) | A duração da sandbox, o prazo do comando e o timeout da requisição são configuráveis separadamente. O cliente combina prazo da requisição com `AbortSignal`. [Comandos](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/commands/index.ts#L76), [cancelamento](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/connectionConfig.ts#L160) |
| Comandos em segundo plano e saída | `detached: true` retorna um handle. `wait()` observa a conclusão e `logs()` fornece um iterador assíncrono com a origem da saída. [Tarefas longas](https://vercel.com/docs/sandbox/examples/execute-long-running-tasks) | `background: true` retorna um handle. O SDK oferece callbacks separados para stdout e stderr e métodos para aguardar e encerrar o comando. [Opções](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/commands/index.ts#L49), [handle](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/commands/commandHandle.ts#L100) |
| Portas e URLs HTTPS temporárias | O chamador declara portas na criação e obtém a URL da rota com `domain(port)`. [Exposição de portas](https://vercel.com/docs/sandbox/examples/expose-a-port) | `getHost(port)` deriva o host HTTPS para o serviço no guest. A política de ingresso pode exigir um token de acesso ao tráfego. [Rede](https://docs.e2b.dev/network/internet-access) |
| Snapshots | Um snapshot de filesystem pode servir de origem para criar outra sandbox. Persistência também permite salvar o filesystem entre sessões. [Snapshot e restore](https://vercel.com/docs/sandbox/examples/snapshot-and-restore), [persistência](https://vercel.com/kb/guide/vercel-sandbox-duration-and-persistence) | `createSnapshot` oferece modos de filesystem e completo. O modo completo inclui memória. [Snapshot](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/index.ts#L774), [modos](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/sandboxApi.ts#L535) |
| Autenticação | O SDK usa token OIDC da Vercel ou token de acesso. [Autenticação](https://vercel.com/docs/sandbox/concepts/authentication) | O cliente aceita uma chave de API ou a configuração `E2B_API_KEY`. [Configuração do SDK](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/connectionConfig.ts#L52) |
| Lifecycle | Sandboxes persistentes podem retomar em nova sessão. O serviço distingue stop de delete. [Persistência](https://vercel.com/kb/guide/vercel-sandbox-duration-and-persistence), [SDK TypeScript](https://vercel.com/docs/sandbox/sdk/javascript) | O handle oferece conexão, ajuste de prazo, pause e kill. A política de expiração pode encerrar ou pausar a sandbox. [Lifecycle do SDK](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/index.ts#L608), [política](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/sandboxApi.ts#L613) |

## Aplicação ao Ju-Jail

- O fluxo inicial parte de um cliente local no código servidor e passa
  por criação, uso de um handle pronto, execução, transferência de
  arquivos e encerramento explícito. O SDK concentra serialização,
  cancelamento e interpretação de resultados. A API local opera sem
  autenticação.
  O Runtime governa ownership, admission, expiração, reap e cleanup,
  inclusive quando o cliente se desconecta.
- Prefira um executável e seus argumentos como dados separados, com
  stdout, stderr e código de saída no resultado. Preserve o exit code
  diferente de zero como resultado confirmado e os erros de execução,
  transporte ou resultado indeterminado como condições distintas.
  Preserve o workspace relativo, o suporte binário e os limites
  validados nas operações de arquivo da Fase 7.1. O SDK oferece
  `writeFile`, pois o contrato vigente escreve um arquivo por operação.
- Deixe explícita a diferença entre o TTL da sandbox, o prazo de
  execução de um comando e o cancelamento da espera do consumidor.
  Preserve a distinção entre cancelamento solicitado e conclusão
  confirmada, e a ausência de reenvio automático de mutações com
  resultado indeterminado. Imagens e recursos devem expressar escolhas
  que o operador pode autorizar e o Runtime consegue admitir.
- Comandos em segundo plano, portas, URLs HTTPS e snapshots
  dependem de casos de uso e do suporte correspondente no Runtime.
  Para comandos desse tipo, o desenho deve tratar ownership, espera
  e término de forma explícita. Para URLs, deve definir política de
  ingresso, autenticação e expiração. Para snapshots, deve explicitar
  estado persistido e semântica de restauração.
- Aplique *A Philosophy of Software Design* com módulos profundos.
  O handle deve ocultar sockets, vsock, PIDs, cgroups, caminhos do host
  e configuração do jailer, preservando as garantias observáveis do
  Runtime. Use semântica familiar quando ela satisfizer o produto.
  Nomes e padrões de serviços gerenciados servem como referência para
  a interface, sem exigir mudanças na infraestrutura Go validada.

## Transporte e geração do SDK

- `openapi-typescript` gera DTOs diretamente do OpenAPI 3.0.4. O CI
  verifica regeneração e compara o contrato com a base usando oasdiff.
  Avaliamos `openapi-fetch` para as chamadas tipadas. Fetch nativo
  atende às operações com respostas limitadas. `node:http` e
  `stream.pipeline` atendem aos fluxos incrementais, pois o download
  precisa ler o trailer `Ju-Jail-Result` após o último byte.
  [openapi-typescript](https://openapi-ts.dev/), [openapi-fetch](https://openapi-ts.dev/openapi-fetch/),
  [Trailers HTTP](https://nodejs.org/docs/latest/api/http.html#messagetrailers),
  [pipeline](https://nodejs.org/docs/latest/api/stream.html#streampipelinesource-transforms-destination-options),
  [oasdiff](https://www.oasdiff.com/docs), [TypeScript](https://www.typescriptlang.org/docs/tsconfig/).
- O filesystem do E2B também trabalha com corpos binários e streams.
  O SDK Ju-Jail confirma o trailer gerado pela sua própria API antes de
  devolver sucesso. A suíte usa `node:test` com HTTP em loopback, e
  o pacote tem zero dependências npm em produção.
  [Filesystem E2B](https://github.com/e2b-dev/E2B/blob/main/packages/js-sdk/src/sandbox/filesystem/index.ts),
  [Node.js test runner](https://nodejs.org/docs/latest/api/test.html).

## Referências de infraestrutura

A revisão das fronteiras preservou o HTTP local como único transporte
do SDK. Os componentes abaixo pertencem ao Runtime ou ao guest.

| Referência | Fronteira preservada |
| --- | --- |
| [Firecracker vsock](https://github.com/firecracker-microvm/firecracker/blob/main/docs/vsock.md) e [Firecracker Go SDK](https://github.com/firecracker-microvm/firecracker-go-sdk) | O Go controla a VM e o transporte do guest. |
| [Flintlock](https://github.com/liquidmetal-dev/flintlock) e [Kata Agent](https://github.com/kata-containers/kata-containers/tree/main/src/agent) | O ciclo de vida e os agentes subordinados permanecem atrás do supervisor. |
| [containerd/cgroups](https://github.com/containerd/cgroups/blob/main/cgroup2/manager.go) e [Firecracker containerd](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/docs/shim-design.md) | Isolamento, limites, reap e limpeza continuam de responsabilidade do Runtime. |
| [mdlayher/vsock](https://github.com/mdlayher/vsock/blob/main/vsock_linux_test.go) | As conexões do guest têm lifecycle próprio e o SDK usa os prazos e resultados da API. |
