# Ju-Jail Sandbox Runtime & TypeScript SDK

A lightweight Firecracker-based sandbox runtime for isolated code execution,
with a TypeScript SDK for AI agent applications.

## Produto e consumidor

O Ju-Jail fornecerá ambientes isolados para executar código, comandos e
operações de arquivos dentro de microVMs Firecracker. O consumidor principal
é um projeto externo Next.js/TypeScript que desenvolve e orquestra agentes
de IA. Esse consumidor poderá executar localmente ou remotamente, com acesso
autenticado ao Runtime em um host Linux com KVM. O provedor de hospedagem
do consumidor permanece uma escolha da aplicação.

A implementação atual oferece fundação Go, diagnóstico do host, cliente
Firecracker e supervisor do jailer. A execução de workloads em sandbox,
a Sandbox HTTP API, o SDK TypeScript e o Guest Agent estão planejados.
As entregas e pendências de revisão são descritas no [roadmap](roadmap.md).

## Responsabilidades

| Componente | Responsabilidades |
| --- | --- |
| Ju-Jail Runtime, Go | Ciclo de vida de sandboxes e microVMs, provisionamento, integração Firecracker/jailer, supervisão, ownership, admission e limites de CPU/memória, comunicação com guest, execução, arquivos, isolamento de rede, cancelamento, timeouts, rollback, cleanup e diagnóstico operacional |
| Sandbox HTTP API, futura | Contratos versionados, operações orientadas a sandbox, autenticação, autorização por ownership, validação de requests, limites de entrada/saída e prazos de operação |
| TypeScript SDK, futuro | Interface de alto nível, tipos, serialização, desserialização, autenticação, cancelamento, erros, handles de sandboxes e streaming quando necessário |
| Guest Agent, futuro | Handshake de readiness, execução com argumentos, diretório e ambiente, saída/exit code, cancelamento e arquivos dentro do guest |
| Aplicação Next.js externa | LLMs, prompts, agentes, orquestração, tool calling, memória dos agentes, workflows, UI, scheduling da aplicação e lógica de negócio |

O Runtime permanece independente dos frameworks de IA. O SDK traduz os
contratos da Sandbox API e o Runtime concentra as decisões de microVMs e
os limites de segurança. Os consumidores operam com handles de sandbox,
comandos e arquivos. Endpoints Firecracker, sockets Unix, PIDs, argumentos
do jailer, layout do chroot, ioctls KVM, locks e protocolo interno de guest
ficam sob responsabilidade dos módulos internos.

## Experiência pretendida do SDK

Vercel Sandbox e E2B são as [referências primárias de experiência do
desenvolvedor](sdk-developer-experience.md).

O exemplo abaixo é uma proposta para discussão. A API e o nome
`@ju-jail/sdk` são provisórios, e o pacote ainda será implementado.

```typescript
import { JuJail } from "@ju-jail/sdk";

const client = new JuJail({
  baseUrl: process.env.JU_JAIL_URL!,
  apiKey: process.env.JU_JAIL_API_KEY!,
});

const sandbox = await client.create({
  cpus: 1,
  memoryMiB: 256,
  ttlMs: 120_000,
});

try {
  await sandbox.files.write(
    "/workspace/main.py",
    "print(2 + 2)"
  );

  const result = await sandbox.exec({
    command: "python3",
    args: ["/workspace/main.py"],
    timeoutMs: 10_000,
  });

  console.log(result.stdout);
  console.log(result.exitCode);
} finally {
  await sandbox.close();
}
```

A primeira superfície deverá permitir criar, inspecionar e fechar sandboxes,
executar comandos e ler/escrever arquivos. Streaming, cancelamento de
comandos pelo SDK, diretórios, estatísticas, pause/resume e snapshots serão
avaliados conforme necessidade. O Runtime deverá suportar cancelamento
e limites desde as operações correspondentes.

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

Os contratos definitivos de API e SDK, autenticação, transporte HTTP seguro,
modelo de ownership, credenciais por consumidor, idempotência, streaming,
expiração e comportamento após desconexão exigem desenho e revisão nas suas
fases. Imagens de guest, kernel/rootfs, política de distribuição e protocolo
vsock também precisam de definição antes da implementação correspondente.

A próxima entrega recomendada é concluir a revisão da confiabilidade e o
smoke privilegiado do jailer, e então preparar o primeiro boot real em um
recorte de lifecycle interno. O [roadmap](roadmap.md) define a sequência
sem iniciar essas implementações neste pivot.
