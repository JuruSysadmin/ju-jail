# Ju-Jail TypeScript SDK

Cliente ESM para Node.js 24 ou superior. O pacote `@ju-jail/sdk` v0.1.0 é
privado enquanto o nome e o processo de publicação são avaliados. Não
publique no npm automaticamente. A API HTTP do Ju-Jail roda em loopback e
opera sem autenticação. Use o SDK no código servidor de um consumidor
confiável. Mantenha a API fora do navegador, de proxies externos e de
túneis públicos.

A Fase 9 está [aprovada tecnicamente](../docs/phase-9-sdk.md): dez testes,
typecheck, Biome, build, auditoria npm sem vulnerabilidades, tipos
OpenAPI sincronizados, `make check` / `make integration` e smoke KVM
(`TestRealLocalAPI` em 5,69 s, unidade `0/SUCCESS`, 30 MiB com SHA-256,
cancelamento, cleanup e reuso de capacidade).

Na raiz do repositório, com Node.js na versão de [`.node-version`](.node-version),
prepare o exemplo para um frontend Ju-Jail já iniciado.

```bash
npm --prefix sdk ci --ignore-scripts
npm --prefix sdk run build
node sdk/examples/basic.mjs
```

## Sandboxes, arquivos pequenos e execução

```ts
import { Sandbox } from "@ju-jail/sdk";

const sandbox = await Sandbox.create({
  baseUrl: "http://127.0.0.1:8080",
  ttlSeconds: 60,
  timeoutMs: 135_000,
});

try {
  await sandbox.writeFile("input.txt", "Olá do Ju-Jail\n");
  const bytes = await sandbox.readFile("input.txt");
  const result = await sandbox.runCommand(
    "/bin/cat",
    ["/run/ju-jail-files/workspace/input.txt"],
    { timeoutMs: 2_000 },
  );

  console.log(bytes.toString("utf8"), result.stdout.toString("utf8"));
  console.log(result.exitCode, result.stderr.toString("utf8"));
} finally {
  await sandbox.stop();
}
```

`Sandbox.get(id, options)` consulta a sandbox existente. `state` e
`expiresAt` descrevem a última consulta ou criação. `runCommand` envia
o executável e cada argumento ao guest. `cwd`, `env` e o prazo de execução
são opcionais. O resultado contém `stdout` e `stderr` como `Buffer` e
`exitCode` como número, inclusive quando ele é diferente de zero.
`writeFile` aceita texto, `Uint8Array` e `Buffer`; `readFile` devolve
`Buffer`. Para arquivos grandes, use as operações de streaming abaixo.

Todas as operações aceitam `signal`. O TTL controla a vida da sandbox,
o `timeoutMs` de `runCommand` controla o prazo do comando no guest e o
`timeoutMs` de `create` ou `get` configura o prazo HTTP do handle,
inclusive para uploads e downloads. O padrão HTTP é 135 s e a URL padrão
é `http://127.0.0.1:8080`. Um `fetch` injetado pode substituir o transporte
das requisições de JSON e arquivos pequenos em testes. Se o processo
Node usar um proxy global para Fetch, configure `NO_PROXY` para incluir
o endereço de loopback efetivo, ou injete um Fetch direto.
[Configuração de proxy do Node.js](https://nodejs.org/docs/latest-v24.x/api/http.html#built-in-proxy-support)

## Streaming e cancelamento

`upload` e `download` aceitam streams Node e Web. `upload` também
aceita texto ou bytes. O upload incremental preserva a pressão do
destino. O download encerra o destino ao receber os bytes e confirma a
integridade via trailer HTTP retornado pelo Runtime. Publique um
arquivo local somente após a resolução de `download`. Uma falha pode
deixar bytes parciais no destino. O exemplo usa um arquivo temporário
privado, criado no mesmo diretório de destino.

```ts
import { createReadStream, createWriteStream } from "node:fs";
import { mkdtemp, rename, rm } from "node:fs/promises";
import { join } from "node:path";

const signal = AbortSignal.timeout(90_000);
await sandbox.upload("workbook.xlsx", createReadStream("./input.xlsx"), {
  signal,
});

const staging = await mkdtemp("./.ju-jail-download-");
const temporary = join(staging, "result");
try {
  await sandbox.download(
    "workbook.xlsx",
    createWriteStream(temporary, { flags: "wx", mode: 0o600 }),
    { signal },
  );
  await rename(temporary, "./result.xlsx");
} finally {
  await rm(staging, { recursive: true, force: true });
}
```

Para cancelar por um evento do chamador, passe `controller.signal` e
chame `controller.abort()`. O cancelamento fecha a operação HTTP; a
promessa pode aguardar callbacks de finalização ou cancelamento
fornecidos pelo stream do consumidor.

## Erros e idempotência

`JuJailError.kind` distingue `capacity`, `not_found`, `timeout`,
`cancelled`, `limit`, `indeterminate`, `transport`,
`cleanup_pending`, `protocol` e `http`. Use `code`, `status`,
`requestId` e `retryAfterSeconds` para correlacionar a resposta
quando a API fornecer esses campos. `outcomeUnknown` indica que a
mutação pode ter ocorrido. Se a criação precisar ser retomada pelo
consumidor, reutilize o mesmo `idempotencyKey` e os mesmos parâmetros
enquanto o registro original estiver ativo. O SDK gera uma chave por
criação quando o consumidor não fornece uma e a inclui nos erros
tipados dessa operação. Uma resposta de cleanup pendente permite
consultar o estado e repetir `stop` explicitamente. O SDK não reenvia
mutações automaticamente.

## Instalação em outro projeto Next.js

O pacote não está no registry npm. No mesmo host, gere um tarball após
o build e instale-o no app Next.js (somente no servidor — Route Handlers,
Server Actions ou scripts Node).

```bash
# No repositório ju-jail/runner
mise exec node@24.22.2 -- npm --prefix sdk ci --ignore-scripts
mise exec node@24.22.2 -- npm --prefix sdk run build
(cd sdk && mise exec node@24.22.2 -- npm pack)
# Copia ju-jail-sdk-0.1.0.tgz para o projeto Next.js, depois:
npm install ./ju-jail-sdk-0.1.0.tgz
```

Alternativa por caminho local (após o build do SDK):

```bash
npm install /home/jurusysadmin/projetos/ju-jail/runner/sdk
```

Exemplo mínimo em um Route Handler (App Router). A API precisa estar
escutando em loopback; não exponha o Runtime.

```ts
import { Sandbox } from "@ju-jail/sdk";

export async function POST() {
  const sandbox = await Sandbox.create({
    baseUrl: process.env.JU_JAIL_URL ?? "http://127.0.0.1:8080",
    ttlSeconds: 60,
  });
  try {
    await sandbox.writeFile("hello.txt", "Olá do Next.js\n");
    const result = await sandbox.runCommand("/bin/cat", [
      "/run/ju-jail-files/workspace/hello.txt",
    ]);
    return Response.json({
      exitCode: result.exitCode,
      stdout: result.stdout.toString("utf8"),
    });
  } finally {
    await sandbox.stop();
  }
}
```

`package.json` declara `exports` com `types` (`dist/index.d.ts`) e
`import` (`dist/index.js`), `engines.node >= 24`, e `files` limitado a
`dist` e `README.md`. `npm pack --dry-run` lista apenas esses artefatos.
`node_modules/`, `dist/` e `.test-dist/` não entram no Git.

## Contratos e testes

`docs/openapi.yaml` gera os tipos versionados em
`src/generated/openapi.ts`. A partir de `sdk/`, rode `npm run generate`
após mudanças intencionais no contrato. O CI verifica o arquivo
gerado com `npm run check:types` e compara a especificação com a base
da alteração usando oasdiff. Os testes usam `node:test` e incluem
HTTP real em loopback, 30 MiB binários e trailer de integridade.
Execute `npm run typecheck`, `npm run lint`, `npm test`,
`npm run build` e `npm run audit` no diretório `sdk/`.

## Smoke no Linux com KVM

Execute manualmente a partir da raiz do repositório com a identidade
não privilegiada usada no smoke da Fase 8. O harness usa `sudo` apenas
para iniciar a unidade systemd delegada e isolada. O frontend e o
processo Node rodam com o UID/GID do operador. O comando abaixo
reutiliza os artefatos validados da Fase 8 no host de desenvolvimento.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
unset GOROOT
mise exec node@24.22.2 -- npm --prefix sdk ci --ignore-scripts
mise exec node@24.22.2 -- npm --prefix sdk run build

run_dir="$HOME/.cache/ju-jail-stream.vb0SgzfT"
boot="$run_dir/boot.LX2b1jJe"
TMPDIR="$run_dir" GOTMPDIR="$run_dir" mise exec go@1.27.5 node@24.22.2 -- \
  scripts/smoke-guest-agent.sh "$boot/a.ext4" "$boot/vmlinux-6.18.65" \
  "$run_dir/derived" sdk
```

Em outro host, aponte os três argumentos para a imagem base, o kernel
e o diretório derivado verificados. O cenário SDK de `TestRealLocalAPI`
passou em **5,69 s** com unidade systemd `0/SUCCESS`. Executa um script
no guest, verifica stdout, stderr e código de saída, compara o SHA-256
de 30 MiB no host e no guest, cancela um download e encerra a sandbox.
A segunda criação usa a única vaga de admissão e verifica seu workspace
isolado. O harness verifica o desaparecimento dos cgroups e workspaces
antes de encerrar.
