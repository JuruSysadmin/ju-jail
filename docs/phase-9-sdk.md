# Fase 9 — TypeScript SDK

O pacote `@ju-jail2/sdk` v0.1.0 é o cliente ESM server-side da Sandbox
HTTP API. A validação original da Fase 9 usou o modo local sem autenticação;
esse modo agora exige seleção explícita. O acesso remoto usa
[Cloudflare Access](cloudflare-access.md).
Publicado no npm como `@ju-jail2/sdk` v0.1.0 (`publishConfig.access:
public`).

## Superfície

| Operação | Resultado |
| --- | --- |
| `Sandbox.create` / `Sandbox.get` | Handle pronto com `id`, `state` e `expiresAt` |
| `runCommand` | Executável e argumentos tipados; `stdout`/`stderr` como `Buffer` |
| `writeFile` / `readFile` | Arquivos pequenos (texto ou bytes) |
| `upload` / `download` | Streams Node/Web com confirmação do trailer HTTP |
| `stop` | Encerramento explícito; cleanup pendente exige nova tentativa |
| `JuJailError` | `kind`, `code`, `status`, `requestId`, `retryAfterSeconds` |

Os tipos em `src/generated/openapi.ts` vêm de
[openapi.yaml](openapi.yaml). Após mudanças intencionais no contrato,
regenere com `npm run generate` no repositório [ju-jail-sdk](https://github.com/JuruSysadmin/ju-jail-sdk). O CI do SDK executa
`npm run check:types` e compara a especificação com oasdiff.

## Quality gates (reexecução)

| Gate | Resultado |
| --- | --- |
| Node.js | 24.22.2 (`ju-jail-sdk` `.node-version`) |
| `npm ci --ignore-scripts` | Instalação reproduzível pelo lockfile |
| `npm run check:types` | Tipos gerados sincronizados com OpenAPI |
| `npm run typecheck` / `lint` / `test` / `build` / `audit` | Dez testes aprovados; 0 vulnerabilidades |
| `npm pack --dry-run` | 12 arquivos (`dist/` + `README.md` + `package.json`) |
| `make check` / `make integration` | Gates Go aprovados |

`node_modules/`, `dist/` e `.test-dist/` ficam fora do Git
(`ju-jail-sdk` `.gitignore`). Credenciais e artefatos temporários não entram no
pacote. Zero dependências npm de produção.

## Resultado do smoke em KVM

`TestRealLocalAPI` com o cenário SDK passou em **5,69 s**. A unidade
systemd terminou com `0/SUCCESS`. O smoke executou o SDK real contra a
API local: script no guest com stdout, stderr e exit code, transferência
de **30 MiB** com SHA-256 no host e no guest, cancelamento de download,
cleanup, e reutilização da única vaga de admissão com workspace isolado.

Procedimento e artefatos: [ju-jail-sdk README](https://github.com/JuruSysadmin/ju-jail-sdk#smoke-no-linux-com-kvm).

## Consumo a partir de outro projeto

```bash
npm install @ju-jail2/sdk
```

Exemplos e o procedimento estão em
[ju-jail-sdk](https://github.com/JuruSysadmin/ju-jail-sdk).
