# Fase 8 — Desenho da Sandbox HTTP API

Este é o planejamento futuro da API após a Fase 7.2.

O MVP entrega um fluxo server-side para o Next.js criar uma sandbox
pronta, escrever arquivos, executar um comando, ler resultados e
encerrar a sandbox. O Guest Agent e o workspace usam o virtio-vsock já
validado. A rede da microVM fica desabilitada. O servidor HTTP é a
interface entre o consumidor e o Runtime no host. A fase do SDK segue a
API e usa o mesmo contrato. [Referências da experiência do SDK](sdk-developer-experience.md).

## Contrato proposto

Use OpenAPI 3.0.4 como fonte dos contratos de transporte, com `operationId`
estável, esquema de autenticação e erros documentados. O roteamento por
método e caminho cabe no `http.ServeMux`. Para esta superfície, o
ponto de partida é handler tipado com `net/http` e testes de conformidade.
O `oapi-codegen` pode gerar tipos e adaptadores `std-http-server` +
`strict-server` se reduzir duplicação quando o contrato for implementado.
O exemplo upstream usa middleware próprio de autenticação e seus testes
exercitam o adaptador sobre ServeMux. A geração, mesmo no modo estrito,
precisa de validação de limites, autorização e invariantes do Runtime.
[OpenAPI 3.0.4](https://spec.openapis.org/oas/v3.0.4.html),
[`net/http`](https://pkg.go.dev/net/http),
[exemplo stdhttp autenticado](https://github.com/oapi-codegen/oapi-codegen/tree/0688c855d39ce0b5b75c60cd514a27118e3194f4/examples/authenticated-api/stdhttp),
[testes strict stdhttp](https://github.com/oapi-codegen/oapi-codegen/tree/0688c855d39ce0b5b75c60cd514a27118e3194f4/internal/test/servers/strict/stdhttp).

| Operação | Semântica proposta |
| --- | --- |
| `POST /v1/sandboxes` | Aceita perfil autorizado e TTL limitado, com `Idempotency-Key`. `201` entrega ID opaco, estado e prazo após a prontidão do Guest Agent. |
| `GET /v1/sandboxes/{id}` | Consulta estado e prazo da instância. As evidências internas de VMM, guest e cleanup têm significados próprios. |
| `POST /v1/sandboxes/{id}/exec` | Aceita executável, argv e timeout limitado. Resultado confirmado inclui stdout, stderr e código de saída, inclusive quando diferente de zero. |
| `PUT /v1/sandboxes/{id}/files?path=…` | Recebe `application/octet-stream`. Escreve no workspace por caminho relativo com o limite corrente de 16 KiB. |
| `GET /v1/sandboxes/{id}/files?path=…` | Retorna bytes de arquivo com o mesmo limite. O caminho é um parâmetro único para preservar a fronteira do workspace sem depender do roteamento ou de escapes de segmento. |
| `DELETE /v1/sandboxes/{id}` | Inicia ou repete a observação do encerramento. `204` confirma `Released`. `202` sinaliza cleanup sob ownership do Runtime quando terminar excede o orçamento do request. |
| `GET /healthz` e `GET /readyz` | Expõem somente saúde do frontend e aptidão para aceitar requests. Readiness exige canal local e supervisor apto após reconciliação. |

Use problemas tipados `application/problem+json` com identificador
estável, status e ID de correlação. Mapeie autenticação ausente ou
inválida para `401`, escopo insuficiente para `403` e instância ausente
ou pertencente a outro consumidor para o mesmo `404`. Distinga limites
de entrada (`413`), slot ocupado ou conflito de idempotência (`409`),
rate limiting (`429`), capacidade ou indisponibilidade (`503`) e prazo
expirado. Resultado indeterminado tem código próprio, inclusive quando
o transporte é interrompido antes de o servidor conseguir responder.
Esses erros não expõem caminhos do host, stderr de infraestrutura,
segredos ou conteúdo de requests. [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457.html),
[HTTP Semantics](https://www.rfc-editor.org/rfc/rfc9110.html).

## Identidade, privilégios e limites

- A API usa chave de serviço no header `Authorization: Bearer`.
  Configuração local associa credenciais de alta entropia a um
  `consumer_id` estável e a operações permitidas. A rotação troca
  credenciais e mantém o mesmo principal e seus recursos. Compare
  verificadores de tamanho fixo em tempo constante. Use credenciais
  casadas com o serviço e mantenha o token no backend Next.js.
- O frontend público roda sem root em loopback no MVP, para consumo
  local do backend Next.js. Um supervisor em processo separado é dono
  do Manager, do jailer e dos cgroups delegados. O canal entre ambos
  usa socket Unix privado, com permissões restritas e verificação do
  UID do peer via `SO_PEERCRED`. O protocolo local aceita operações
  tipadas e limitadas. O supervisor resolve perfis do operador e
  seleciona binários, UID/GID do jail, artefatos e caminhos. O frontend
  recebe somente a capacidade de solicitar operações de sandbox.
- Cada handle público vincula o principal à instância concreta e ao
  handle do Manager. Toda operação verifica escopo, ownership e
  identidade da instância, inclusive durante Stop e cleanup pendente.
  O supervisor mantém esse vínculo ao longo do lifecycle. O principal
  deriva da credencial validada pelo frontend, jamais de um campo do
  request. IDs públicos ficam vinculados à geração, de modo que um
  handle antigo fica incapaz de alcançar uma instância que reutilize
  o ID lógico interno. A fronteira de confiança local termina no UID
  dedicado do frontend.
- Limite o corpo com `http.MaxBytesReader` antes de decodificar, com
  teto por operação, inclusive para transferências chunked. Para
  JSON, valide tipos, campos desconhecidos, consumo do corpo completo
  e tamanho após decodificação. Propague os limites do guest de
  comando e de 64 KiB por stream de saída. Orce a Base64 quando a saída
  for codificada em JSON. Use `ReadHeaderTimeout`, `MaxHeaderBytes`,
  prazos de leitura e escrita compatíveis com o tempo de cada operação
  e contexto fim a fim.
- Aplique limite global de ingressos e concorrência antes de trabalho
  caro, e limite por `consumer_id` para operações autenticadas.
  Acrescente `Retry-After` ao rate limiting quando o prazo for
  conhecido. O admission existente continua responsável por CPU,
  memória, TTL, reservas e slot do guest, inclusive sob concorrência.

[Unix sockets e SO_PEERCRED](https://man7.org/linux/man-pages/man7/unix.7.html),
[autorização por objeto](https://owasp.org/API-Security/editions/2023/en/0xa1-broken-object-level-authorization/),
[limites HTTP no Go](https://pkg.go.dev/net/http#MaxBytesReader).

## Idempotência, cancelamento e recuperação

- Em criação, reserve a chave antes do provisionamento por
  `consumer_id`, operação e impressão do request validado. Uma chave
  igual com corpo diferente devolve conflito. Um request simultâneo
  com a mesma chave só observa a operação original. Replays dentro da
  janela publicada devolvem o mesmo ID e resultado conhecido, mesmo
  se a instância já foi encerrada. Registros em andamento precisam
  sobreviver a reinício antes que o serviço possa prometer deduplicação
  entre processos. Para o MVP, avalie um registro local pequeno e
  limitado, sem banco externo. Uma operação em estado incerto após
  recuperação nunca é executada novamente só porque a chave reapareceu.
- Exec e escrita de arquivo têm envio único pelo SDK e pela API.
  Transporte perdido após o envio pode deixar o resultado
  indeterminado. Uma leitura posterior pode observar o estado de um
  arquivo. Uma escrita anterior pode ter sido aplicada, inclusive
  quando o request foi cancelado. Não se presume que um comando pode
  ser repetido. Stop é idempotente para a instância vinculada, com
  liberação observável até a conclusão e um registro terminal de
  duração limitada para respostas repetidas.
- O TTL é próprio da sandbox. O prazo de execução limita o guest e o
  contexto do request limita a espera e o I/O. Propague desconexão
  à operação em voo. Uma criação abortada antes do handoff segue
  rollback. Depois do handoff, o Runtime mantém a sandbox até Stop
  ou TTL. Se a resposta de criação se perder, a chave preserva a
  identidade da operação original.
- No shutdown, desative readiness e novas admissões. O frontend
  drena HTTP com `http.Server.Shutdown` em prazo limitado e cancela
  operações remanescentes ao esgotá-lo. O supervisor interrompe
  operações e aguarda Stop, reap e `Released` com seu próprio prazo,
  preservando o estado das falhas de cleanup. Se o frontend morrer
  isoladamente, o supervisor mantém TTL, ownership e recuperação.
- Para reinício do supervisor, use um unit systemd dedicado e
  `KillMode=control-group` como contenção final. Reconcilie apenas
  recursos que o Runtime consegue atribuir com segurança a seu próprio
  workspace e cgroup. O desenho requer evidência verificável da
  identidade gravada no provisionamento, vazio no cgroup e cleanup
  confirmado antes de devolver reservas ou liberar o ID. Se a
  identidade ou o reap não puderem ser confirmados, conserve a
  reserva e bloqueie a reutilização correspondente. A recuperação
  após crash deve ser exercitada em integração antes de expor o MVP.

[Idempotência de criação do E2B](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/spec/openapi.yml#L5362),
[Shutdown no Go](https://pkg.go.dev/net/http#Server.Shutdown),
[systemd KillMode](https://www.freedesktop.org/software/systemd/man/latest/systemd.kill.html).

## Conexão HTTP tardia do Firecracker

Hoje readiness e a Sandbox usam clientes que capturam o mesmo caminho
`api.sock` para o ID lógico. No Go 1.27.5, o `http.Transport` pode
retornar do `RoundTrip` cancelado enquanto o dial termina.
`CloseIdleConnections` não fornece uma barreira de conclusão. Um
experimento local com listeners Unix e o transport real, em dez
repetições com race detector, inseriu uma barreira no dial para simular
o intervalo entre a última checagem de cancelamento e `connect(2)`.
Ao reutilizar o caminho, o sucessor aceitou a conexão. Com outro nome
físico, o dial antigo recebeu `ENOENT`. A prova controla a janela
no teste e não demonstra entrega de requisição nem mutação no VMM
sucessor. [Código do transporte Go 1.27.5](https://github.com/golang/go/blob/go1.27.5/src/net/http/transport.go#L1587),
[registro da Fase 6.2](guest-agent-vsock.md#risco-registrado-no-socket-http-do-firecracker).

O menor candidato é um basename exclusivo da geração, definido no
supervisor antes de iniciar os clientes. Passe o mesmo nome para
`--api-sock`, validação de comprimento, readiness, provisionamento
e Stop. O workspace e o cgroup continuam sob o mesmo ownership do
jailer e se liberam na sequência de hoje. `Manager.Lookup` continua
resolvendo o ID lógico. `Released`, reservas e referências de I/O
continuam vinculados à instância. Um workspace exclusivo por geração
também resolveria o namespace do socket, com impacto maior em
ownership, caminhos derivados e rollback.

Um nome de até oito bytes preserva o orçamento atual de `api.sock`.
O caminho absoluto precisa ter no máximo 107 bytes no Linux para
reservar o terminador no campo de 108 bytes. Um contador com alfabeto seguro e
largura fixa pode garantir unicidade enquanto houver um único
supervisor por base e sua exclusividade durar até o fim dos dials.
É preciso validar a exclusividade entre processos, falhar antes de
esgotar a sequência e testar handoff e reinício. Se essa exclusividade
não puder ser provada, a alternativa é registrar a geração em estado
local da base. Um nome aleatório curto, sozinho, reduz a probabilidade
de colisão e não garante a propriedade. Os testes devem cobrir limites
de caminho, rollback, socket correto em cada fase, dial tardio e
reutilização após `Released`. A implementação e a regressão da correção são registradas na
[documentação da Fase 7.2](guest-networking.md#socket-físico-por-geração).
[Jailer v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs),
[`unix(7)`](https://man7.org/linux/man-pages/man7/unix.7.html).

## Pesquisa e reutilização

| Referência consultada | Aplicação ao desenho |
| --- | --- |
| [Firecracker v1.17.0, jailer](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs) e [testes da API](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/tests/integration_tests/functional/test_api.py) | Fronteira de privilégio, identidade do chroot e API interna. |
| [Firecracker Go SDK, Machine](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/ef254567cf5dfd40e096e6e8a7a32c25937463e0/machine.go) | Socket configurável e cleanup em ordem inversa. O supervisor local já detém essas responsabilidades. |
| [E2B, OpenAPI](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/spec/openapi.yml) e [cliente de sandbox](https://github.com/e2b-dev/E2B/blob/2a6afdcb96a522c57da8598f0e564f348af7cf79/packages/js-sdk/src/sandbox/sandboxApi.ts) | Criação com chave idempotente, conflito concorrente, sinais da requisição e contratos tipados. |
| [Flintlock, plano de delete](https://github.com/liquidmetal-dev/flintlock/blob/a224969311887a7bede28f3c06959531d4063889/core/plans/microvm_delete.go) e [testes](https://github.com/liquidmetal-dev/flintlock/blob/a224969311887a7bede28f3c06959531d4063889/core/plans/microvm_delete_test.go) | Sequência para encerrar, liberar overlay e remover estado e sockets. O MVP local preserva o supervisor existente. |
| [Kata Containers, operações e testes do agent](https://github.com/kata-containers/kata-containers/blob/006b4553f4506d4a6d500926b695b51f14e6fd47/src/agent/src/rpc.rs) | Execução e arquivo pertencem ao guest. Preserve a fronteira de filesystem validada no Ju-Jail. |
| [containerd/cgroups, Manager v2](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager.go) e [testes](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager_test.go) | Referência para observar população e liberar cgroups. Reserva e cleanup continuam sob o Manager. |
| [firecracker-containerd, serviço do agent](https://github.com/firecracker-microvm/firecracker-containerd/blob/6052d721aea61a8cad3c347b0c07504ac95d869c/agent/service.go) | Criação, espera, delete e shutdown são responsabilidades distintas. O MVP usa o mesmo lifecycle Go via fronteira local pequena. |
| [mdlayher/vsock, implementação](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock.go) e [testes](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock_test.go) | Preserve transporte e deadlines do Guest Agent durante a adição da API externa. |
| [Vercel Sandbox](https://vercel.com/docs/sandbox) e [exemplos](https://vercel.com/docs/sandbox/examples) | Um handle pronto para o fluxo criar, executar, transferir e fechar. Semânticas de serviços gerenciados entram na avaliação quando houver necessidade no produto. |

## Sequência de entrega

1. Fixar OpenAPI e DTOs, mapear erros, validar autorização entre
   consumidores, limites e idempotência com testes sem KVM.
2. Exercitar frontend sem privilégios e RPC local com o Manager real.
   Cobrir falha de provisionamento, perda de resposta, desconexão,
   desligamento concorrente, recuperação e retenção de reservas.
3. Validar um fluxo offline em KVM, com Next.js server-side via SDK,
   preservação de rootfs e verificação de cleanup, depois dos quality
   gates e da revisão. Networking do guest fica em etapa posterior.
