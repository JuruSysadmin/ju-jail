# Ju-Jail Sandbox Runtime & TypeScript SDK

A lightweight Firecracker-based sandbox runtime for isolated code execution,
with a TypeScript SDK for AI agent applications.

## Produto e consumidor

O Ju-Jail fornece ambientes isolados para executar código, comandos e
operações de arquivos dentro de microVMs Firecracker. O consumidor principal
é um projeto externo Next.js/TypeScript que desenvolve e orquestra agentes
de IA. Esse consumidor pode executar localmente ou remotamente, com acesso
autenticado ao Runtime em um host Linux com KVM. O provedor de hospedagem
do consumidor permanece uma escolha da aplicação.

A implementação atual oferece o runtime Go completo (diagnóstico do host,
cliente Firecracker, supervisor do jailer, ciclo de vida de microVMs,
admission e limites de recursos), o Guest Agent via virtio-vsock, a Sandbox
HTTP API e o SDK TypeScript `@ju-jail2/sdk`, incluindo templates do operador
com envelope de CPU/memória e acesso remoto via Cloudflare Access/Tunnel
com transferências R2. A integração com o consumidor Next.js (Fase 11) está
em curso no projeto externo. As entregas e pendências são descritas no
[roadmap](roadmap.md).

## Responsabilidades

| Componente | Responsabilidades |
| --- | --- |
| Ju-Jail Runtime, Go | Ciclo de vida de sandboxes e microVMs, provisionamento, integração Firecracker/jailer, supervisão, ownership, admission e limites de CPU/memória, comunicação com guest, execução, arquivos, isolamento de rede, cancelamento, timeouts, rollback, cleanup e diagnóstico operacional |
| Sandbox HTTP API | Contratos versionados, operações orientadas a sandbox, Cloudflare Access, autorização por principal/ownership, validação de requests, limites de entrada/saída e prazos de operação |
| TypeScript SDK | Interface de alto nível, tipos, serialização, autenticação server-side, cancelamento, erros, handles de sandboxes e streaming |
| Guest Agent | Handshake de readiness, execução com argumentos, diretório e ambiente, saída/exit code, cancelamento e arquivos dentro do guest |
| Aplicação Next.js externa | LLMs, prompts, agentes, orquestração, tool calling, memória dos agentes, workflows, UI, scheduling da aplicação e lógica de negócio |

O Runtime permanece independente dos frameworks de IA. O SDK traduz os
contratos da Sandbox API e o Runtime concentra as decisões de microVMs e
os limites de segurança. Os consumidores operam com handles de sandbox,
comandos e arquivos. Endpoints Firecracker, sockets Unix, PIDs, argumentos
do jailer, layout do chroot, ioctls KVM, locks e protocolo interno de guest
ficam sob responsabilidade dos módulos internos.

## Experiência do SDK

Vercel Sandbox e E2B permanecem as [referências de experiência do
desenvolvedor](sdk-developer-experience.md). O pacote `@ju-jail2/sdk`
v0.2.0 está implementado; a [Fase 9](phase-9-sdk.md) registra a versão
inicial `0.1.0`. O modo
local opera sem autenticação e exige seleção explícita para desenvolvimento
confiável. O acesso remoto usa Cloudflare Access, validação JWT, scopes e
ownership. Use o SDK apenas em código servidor. O pacote é publicado como
`@ju-jail2/sdk` no registry npm.

```typescript
import { Sandbox } from "@ju-jail2/sdk";

const sandbox = await Sandbox.create({
  baseUrl: "http://127.0.0.1:8080",
  templateId: "base",
  ttlSeconds: 60,
});

try {
  await sandbox.writeFile("main.py", "print(2 + 2)\n");
  const result = await sandbox.runCommand(
    "/usr/bin/python3",
    ["/run/ju-jail-files/workspace/main.py"],
    { timeoutMs: 10_000 },
  );
  console.log(result.stdout.toString("utf8"), result.exitCode);
} finally {
  await sandbox.stop();
}
```

A superfície cobre criar, inspecionar e fechar sandboxes, executar
comandos, ler/escrever arquivos pequenos e transferir streams com
confirmação de trailer. Comandos em segundo plano, portas, pause/resume
e snapshots ficam para fases futuras. Detalhes e instalação em outro
projeto: [ju-jail-sdk](https://github.com/JuruSysadmin/ju-jail-sdk).

## Fronteiras do produto

O Runtime poderá gerenciar várias sandboxes no host local. Distribuição
de workloads entre hosts, Control Plane próprio, scheduler de cluster,
orquestração distribuída, dashboard administrativo e integração Kubernetes
ficam fora do roadmap atual. Integração LLM, providers de IA e orquestração
de agentes pertencem ao consumidor externo.

Redis, Kafka, bancos distribuídos e mensageria dependem de requisitos
concretos para serem avaliados. As dependências atuais estão no
[guia de desenvolvimento](development.md).

## Ownership e segurança

A vida de uma sandbox será governada pelo Runtime com ownership, tempo
máximo de vida e expiração explícitos. Sua duração poderá ultrapassar uma
requisição HTTP ou função serverless. O Runtime deverá manter recursos
sob supervisão após cancelamento, falha ou desconexão do consumidor.

O SDK oferecerá close explícito e cancelamento de operações. O Runtime
também deverá garantir expiração, rollback e cleanup quando o consumidor
não completar seu fluxo de encerramento.

Todo workload será tratado como potencialmente não confiável. Os controles
abaixo pertencem às fases que introduzem as respectivas operações.

- Rede desabilitada por padrão e políticas explícitas de conectividade.
- Filesystem isolado por sandbox e limites de storage.
- Admission de recursos, limites de CPU/memória e concorrência limitada.
- Timeouts de comandos e limite de vida de cada sandbox.
- stdout/stderr e requests/responses com limites de tamanho.
- Cancelamento explícito e cleanup determinístico.
- API autenticada, autorização por ownership e comunicação restrita com guest.
- Credenciais do Runtime disponíveis apenas ao código servidor do consumidor.
- Proteção de credenciais e diretórios do host, devices e sockets internos.
- Execução de comandos de workloads exclusivamente dentro do guest.
- Isolamento entre sandboxes, com acesso cruzado sujeito à autorização.

O Runtime deverá impor os limites independentemente das validações do SDK.
As operações de arquivos precisarão de validação de caminhos no filesystem
do guest. Montagens arbitrárias do host, acesso automático às suas
credenciais, exposição do socket Firecracker, alterações arbitrárias de
capabilities e endpoints privilegiados públicos ficam proibidos.

## Decisões ainda pendentes

Contratos de API/SDK, autenticação, transporte, ownership, credenciais por
consumidor, idempotência, streaming, expiração e comportamento após
desconexão estão definidos e implementados (Fases 8–10), assim como imagens
de guest, kernel/rootfs e o protocolo vsock do Guest Agent.

Permanecem planejadas o hardening de produção (Fase 12: crash recovery,
reconciliação de órfãos, testes adversariais, proteção contra abuso e
observabilidade) e a performance guiada por medições (Fase 13: snapshots,
warm pools, latências e benchmarks de capacidade). O [roadmap](roadmap.md)
define a sequência; a próxima entrega é concluir a integração Next.js
(Fase 11) no consumidor externo.
