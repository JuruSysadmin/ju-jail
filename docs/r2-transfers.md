# Transferência de arquivos grandes via R2

O SDK usa a API Ju-Jail para autorizar, confirmar e liberar transferências
remotas. Os bytes passam diretamente entre SDK e R2. O supervisor importa ou
exporta o objeto com o protocolo virtio-vsock já usado pelo Guest Agent.
As rotas já existentes de streaming ficam disponíveis para o SDK em loopback.
O SDK atualizado exige o servidor com suporte a R2 quando a URL é HTTPS.
As chamadas públicas `sandbox.upload()` e `sandbox.download()` mantêm seus
formatos. `download()` também aceita um caminho de destino local para publicar
por rename no mesmo filesystem.

## Contrato e segurança

- O supervisor possui as credenciais S3. O SDK recebe URLs de curta duração
  pelo control path autenticado. Trate a URL como segredo. O SDK envia apenas
  os cabeçalhos do objeto ao domínio S3 canônico do R2 e recusa redirects.
- O bucket é privado e dedicado a uma instância do supervisor. As chaves
  são geradas pelo servidor no prefixo `transfers/`. Cada transferência
  guarda principal, ID e referência à geração da sandbox. Operações de outro
  principal recebem a mesma resposta de uma reserva ausente.
- O tamanho máximo por arquivo é 40 MiB. Há 16 reservas globais, que incluem
  trabalho em progresso e objetos já encerrados cujo prazo de reutilização
  ainda não passou. Cada PUT assina `Content-Length` e `If-None-Match: *`.
  Um segundo PUT não pode sobrescrever o objeto existente. Um upload vazio
  verifica o digest vazio na API e usa diretamente a publicação no guest.
- O supervisor lê o objeto para um arquivo temporário desvinculado,
  verifica o SHA-256 integral e o tamanho e usa a escrita atômica existente
  do guest. Um objeto regravado após remoção não pode alterar os bytes já
  validados nessa cópia. A confirmação repete o resultado conhecido enquanto
  o lease estiver ativo. Perder a resposta da confirmação pode deixar o
  resultado indeterminado e o SDK não reenvia a mutação.
- O download do guest é verificado antes do PUT ao R2. O SDK valida o
  tamanho e SHA-256 recebido pela API antes de alimentar o destino. Se um
  `Writable` arbitrário falhar durante a cópia local, ele pode ter recebido
  parte dos dados verificados. Para preservar um arquivo de destino, passe o
  caminho a `sandbox.download("saida.bin", "./saida.bin")`. O SDK troca o
  arquivo por rename somente após verificação e escrita completas.
- As leituras R2 podem usar até quatro GETs HTTP Range simultâneos de
  até 4 MiB cada. Cada resposta precisa confirmar seu intervalo exato e
  os bytes são montados em disco antes do SHA-256 completo. Cada escrita
  no R2 continua sendo um único PUT.
- Uma reserva passa por `reserved`, `working`, `ready` (download) e
  `done`. Stop invalida as reservas da sandbox. TTL e expiração cancelam o
  trabalho. O supervisor limpa objetos encerrados e repete a exclusão depois
  da validade da URL e de dois minutos para requisições em curso. URLs já
  emitidas podem continuar válidas até expirar.
- Marcadores gravados antes da emissão da URL retêm a reserva após reinício.
  Na recuperação, o supervisor invalida as antigas transferências, exclui
  os objetos conhecidos e mantém os marcadores durante a janela de replay.
  Uma regra de lifecycle no prefixo remove objetos cujo PUT tenha terminado
  após a última exclusão ou cuja limpeza tenha sido impedida por falha
  persistente. O limite do supervisor cobre reservas que ele acompanha.
  A regra de lifecycle cobre objetos tardios fora dessa janela.

As referências de Firecracker, Firecracker Go SDK, Flintlock, Kata,
containerd/cgroups, firecracker-containerd e mdlayher/vsock orientam as
fronteiras de runtime e lifecycle já existentes. O transporte local
continua no guest. Os exemplos de E2B e Vercel reforçam as operações de
arquivo no handle da sandbox, o que preservamos no SDK.

O AWS SDK for Go v2 fornece o cliente S3 e a assinatura SigV4 de PUT e GET.
A dependência direta inclui os módulos `aws`, `credentials`, `service/s3`
e `smithy-go` para erros tipados. A configuração usa endpoint regional
`auto`, credencial estática restrita ao bucket e retries desabilitados no
cliente. O checksum SHA-256 do conteúdo é calculado pelo Ju-Jail.
[Cloudflare R2](https://developers.cloudflare.com/r2/).
[URLs pré-assinadas](https://developers.cloudflare.com/r2/api/s3/presigned-urls/).
[Compatibilidade S3 e operações condicionais](https://developers.cloudflare.com/r2/api/s3/api/).
[AWS SDK for Go v2](https://github.com/aws/aws-sdk-go-v2).
[E2B](https://github.com/e2b-dev/E2B).
[Exemplos da Vercel](https://vercel.com/docs/sandbox/examples).

## Preparação operacional

Depois de aprovação, provisione um bucket privado dedicado de staging,
por exemplo `ju-jail-transfers`, com remoção de objetos no prefixo
`transfers/` após um dia como proteção adicional. Autorize um token R2
com leitura e escrita de objetos apenas nesse bucket. Use um bucket
distinto para cada instalação do supervisor.
[Lifecycle de objetos](https://developers.cloudflare.com/r2/buckets/object-lifecycles/).

```bash
cf r2 buckets create --name ju-jail-transfers
cf r2 buckets lifecycle replace ju-jail-transfers --body "$(cat deploy/r2-lifecycle.json)"
```

No JSON privado do supervisor, adicione
`"r2":{"account":"<account-id>","bucket":"ju-jail-transfers"}`. Grave
`access_key_id` e `secret_access_key` em um JSON
`/etc/ju-jail/r2.json` root-owned com modo `0600`. Adicione
`LoadCredential=r2.json:/etc/ju-jail/r2.json` em um drop-in de
`ju-jail-supervisor.service`. O frontend HTTP, o Next.js, o conector e o guest
não precisam desse arquivo. Instale o binário Go compilado e verifique o
SHA-256. Inicie a instalação em loopback, confira readiness e recusa sem
JWT e só depois restaure o DNS e ingress protegidos para o smoke autorizado.

Use o SDK compilado do checkout no playground para esse smoke. Suba o
Next.js em loopback, preservando o Service Token atual e a URL HTTPS do
Ju-Jail. Não publique o npm candidato até concluir esta etapa.

## Smoke Cloudflare e R2

1. Com o Runtime instalado via [`deploy/`](../deploy/) e o Tunnel ativo,
   rode o smoke do [`ju-jail-sdk`](https://github.com/JuruSysadmin/ju-jail-sdk)
   apontando para o seu `TUNNEL_HOSTNAME`, com Service Token num env file
   do **consumidor** (nunca no Runtime). Registre readiness válido e as
   recusas anônima, inválida e direta ao origin. A prova compara os 30 MiB,
   o hash lido no guest e o hash do consumidor.
2. Registre os tempos do SDK para upload e download e os eventos do
   supervisor `r2_read`, `guest_import`, `guest_export` e `r2_write`.
   Nos diagnósticos de rede registre apenas método, hostname e duração.
   Confirme que PUT e GET dos objetos usam o hostname S3 do R2. Para medir o
   data path isoladamente, use uma reserva de teste e cronometre os PUT e
   GET pré-assinados no cliente mantendo a URL na memória.
3. Aborte um GET no cliente durante o tráfego do objeto, antes do término
   do corpo, e confirme a liberação da reserva e preservação do destino.
   O abort disparado pelo `Writable` do smoke do SDK verifica também a
   fase local posterior à validação.
4. Em uma aplicação de smoke, autorize separadamente uma segunda
   credencial com principal distinto. Confira acesso próprio via
   `../sdk/examples/isolation-smoke.mjs`; tente confirmar o Transfer ID do
   primeiro principal com a credencial do segundo e exija 404. Verifique
   que o objeto e o destino do primeiro permanecem íntegros.
5. Confira a exclusão do objeto no R2 após confirmação, cancelamento e
   expiração, inclusive após a janela de replay. Confira reap e ausência
   de workspaces e cgroups no supervisor. Reserve novamente a capacidade
   inteira. Preserve evidências sem URLs, credenciais ou conteúdo de guest.

Os testes Go e TypeScript enxergam armazenamento controlado e o
presigner AWS local. O smoke real ainda é necessário para confirmar o
comportamento do R2 e da Cloudflare.

### Evidência do smoke real em 11/12/2026

O bucket privado `ju-jail-transfers` foi provisionado com a regra de
expiração do prefixo e preservou a regra padrão de multipart. O SDK
recebeu `204` em readiness autenticado. A borda recusou acesso anônimo
com `403` e token inválido com `401`. O origin também recusou asserção
ausente ou inválida com `401`.

O primeiro smoke expirou ao ler 30 MiB do R2 no supervisor. Uma leitura
isolada recebeu 5,3 MiB em 20 s. Com até quatro GETs Range simultâneos,
o smoke seguinte completou o upload em 68,1 s e o download em 30,4 s,
com SHA-256 igual no consumidor e no guest. O PUT direto do cliente
recebeu `200` em 0,61 s. O supervisor gastou 64,25 s lendo do R2,
49 ms importando no guest, 43 ms exportando e 1,94 s gravando no R2.

O SDK cancelou um GET real do R2 após o primeiro chunk sem escrever
no destino. As cinco lições do playground passaram usando o candidato.
O smoke confirmou a devolução dos slots. Após stop e limpeza, a listagem
mostrou zero objetos temporários, e o supervisor ficou sem workspaces
ou cgroups de VMs. Em uma segunda prova, dois Service Tokens com
principals distintos criaram e consultaram suas próprias sandboxes.
Consultas cruzadas, leitura de arquivo, execução, stop e confirmação de
transferência retornaram `404` para o principal que não era o dono.
