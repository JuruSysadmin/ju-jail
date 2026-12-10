# Pre-Boot Readiness Review — 2026-12-10

Resultado: **primeiro boot ainda bloqueado**. A revisão técnica do supervisor
não encontrou defeito funcional confirmado no runtime. O smoke real com jailer
passou em sessão administrativa, conforme evidência do operador registrada na
[consolidação da Fase 3.3](firecracker-binary-compatibility.md). O PM aprovou
a revisão técnica e a escolha inicial: Firecracker/jailer 1.17.0, kernel Amazon
Linux microVM 6.18, Ubuntu de referência, x86_64, 1 vCPU, 256 MiB e networking
desabilitado. Integridade exata dos guests e evidência de boot continuam pendentes.
Esta aprovação técnica não é evidência de execução privilegiada.

## Revisão independente de a764a99

Revisão do diff, implementação, contratos e testes em uma sessão posterior à
autoria. HEAD inspecionado: `3f56b3d`; os pacotes jailer e Firecracker estavam
idênticos aos de `a764a99`. A alteração desta revisão se restringe ao harness
opt-in do jailer e a este relatório. Não houve reorganização ou mudança no runtime.

| Requisito | Evidência e limite |
| --- | --- |
| Cleanup recuperável | Falhas preservam closure, descritor e identidade; Stop pode repetir a remoção. Testes cobrem restauração, remoção parcial, falha permanente e recuperação concorrente. Erro de Close permanece reportado, conforme contrato. |
| Stop limitado | Duas janelas de ShutdownTimeout, encurtadas pelo contexto. Falha de Kill retorna sem aguardar saída. O prazo limita a espera; não interrompe I/O de filesystem já iniciado. |
| Ownership após timeout | Reaper permanece ativo, workspace fica reservado e o handle informa Exited/ResourcesReleased separadamente. Testes cobrem saída tardia e cancelamento. |
| Um Wait | Há um único `cmd.Wait()`, em `reap`, iniciado após Start bem-sucedido. Wait público e Stop observam canais; não repetem wait do sistema operacional. |
| Workspace | Base privada, caminhos canônicos com ancestrais confiáveis, ID restrito, reserva exclusiva, operações relativas a os.Root e verificação de identidade. Testes preservam destinos de symlinks e recusam substituição. O operador/root e seus caminhos são parte da fronteira de confiança. |
| Processos órfãos | Testes verificam reap, inclusive após falha de Kill e saída tardia. Sem daemonização ou novo namespace de PID, jailer faz exec do VMM. Não é garantia após morte do supervisor ou para descendentes arbitrários; recuperação após reinício está fora do contrato. |
| Regressões | Suíte completa, race/shuffle sem cache, vet e integração Firecracker real passaram. Smoke privilegiado permanece sem evidência. |
| Futuro Sandbox Manager | Start, Stop, Wait e Done escondem processo, locks e layout. O consumidor deve guardar inclusive handle retornado com erro, tratar cleanup pendente e distinguir saída de liberação. Nenhuma interface nova é necessária nesta fase. |

Achado confirmado no teste anterior: `TestRealJailer` chamava Fatal ao receber
erro de Start antes de registrar Stop, perdendo ownership se o rollback estivesse
pendente. Além disso, descartava Exit. O harness agora registra recuperação para
todo handle não nil antes de Fatal, usa contexto de cleanup independente do
cancelamento do teste e exige Exited, ResourcesReleased e handle reapado, além
da ausência do workspace e remoção da base. A execução privilegiada posterior passou com os binários oficiais.

## Validação executada

O `/usr/bin/go` com GOTOOLCHAIN=local é 1.27.3 e falha diante do go.mod 1.27.4.
Uma instalação 1.27.4 já existente foi selecionada apenas no PATH do comando.
Não foram alterados go.mod, Makefile ou gates. O proxy foi limitado ao cache
local para impedir downloads de módulos. O banco de vulnerabilidades foi
consultado normalmente.

Prefixo usado para as execuções bem-sucedidas:

```bash
export PATH=/home/jurusysadmin/.local/share/mise/installs/go/1.27.4/bin:$PATH
export GOTOOLCHAIN=local
export GOPROXY=file:///home/jurusysadmin/go/pkg/mod/cache/download
```

| Comando na raiz runner/ | Resultado |
| --- | --- |
| `make check` | PASS: testes race, formatação, golangci-lint 2.16.0 (0 issues), anti-slop e controles positivo/negativo, govulncheck (sem vulnerabilidades encontradas), actionlint. Reexecutado após alteração do harness. |
| `go vet ./...` | PASS |
| `go test -shuffle=on -count=1 ./...` | PASS |
| `go test -race -shuffle=on -count=1 ./...` | PASS |
| `go test -race -shuffle=on -count=1 -v ./internal/jailer` | PASS, 20 testes; reproduz os cenários corrigidos da Fase 3.2. |
| `go test -tags=jailer_integration -race -shuffle=on -count=1 -v ./internal/jailer` | 20 PASS; TestRealJailer SKIP por UID sem privilégio. **Smoke pendente.** |
| `make integration` | PASS, 4 testes com Firecracker 1.17.0 real; sem boot. |
| `GOOS=darwin GOARCH=arm64 go build ./...` | PASS, compilação cruzada; não execução em macOS. |
| `golangci-lint run --build-tags=jailer_integration ./internal/jailer` e `go vet -tags=jailer_integration ./internal/jailer` | PASS; inclui explicitamente o harness opt-in corrigido. |

Binários instalados reportaram Firecracker v1.17.0 e Jailer v1.17.0.
Não houve sudo, workload, boot de guest, instalação, download de kernel/rootfs,
commit, push ou execução de CI remoto. A inspeção de processos após os testes
não encontrou subprocessos jailer.test/Firecracker remanescentes da execução.

## Smoke privilegiado: comando manual

O smoke com os binários do pacote Arch falhou no `exec` dentro do chroot.
Para repetir com a release oficial verificada e caminhos explícitos, use
o [procedimento da Fase 3.3](firecracker-binary-compatibility.md#repetir-o-smoke-manualmente).
O bloco abaixo registra o procedimento da primeira tentativa.

Pré-requisitos: responsável em host Linux preparado para KVM, namespaces,
chroot, dispositivos e seccomp; `/usr/bin/jailer` e `/usr/bin/firecracker`
confiáveis e da versão 1.17.0. Definir previamente JU_JAIL_SMOKE_UID e
JU_JAIL_SMOKE_GID para uma identidade **dedicada**, não privilegiada, já
provisionada. Não usar o UID do operador ou uma conta compartilhada por conveniência.

A compilação abaixo ocorre sem privilégios e só usa módulos já em cache.
**O responsável executa manualmente o bloco, incluindo sua chamada a sudo.**
O agente não o executou. O trap remove somente o binário temporário do teste;
os recursos do jailer são de responsabilidade do supervisor e do próprio teste.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
(
  set -eu
  : "${JU_JAIL_SMOKE_UID:?defina o UID dedicado}"
  : "${JU_JAIL_SMOKE_GID:?defina o GID dedicado}"
  export PATH=/home/jurusysadmin/.local/share/mise/installs/go/1.27.4/bin:$PATH
  export GOTOOLCHAIN=local
  export GOPROXY=file:///home/jurusysadmin/go/pkg/mod/cache/download
  /usr/bin/jailer --version
  /usr/bin/firecracker --version
  smoke_dir=$(mktemp -d /tmp/jj-smoke-bin.XXXXXXXX)
  trap 'rm -f "$smoke_dir/jailer.test"; rmdir "$smoke_dir"' EXIT
  go test -c -tags=jailer_integration -o "$smoke_dir/jailer.test" ./internal/jailer
  sudo /usr/bin/env PATH=/usr/bin:/bin \
    JU_JAIL_SMOKE_UID="$JU_JAIL_SMOKE_UID" \
    JU_JAIL_SMOKE_GID="$JU_JAIL_SMOKE_GID" \
    "$smoke_dir/jailer.test" -test.run '^TestRealJailer$' -test.count=1 -test.v
)
```

Exigir `--- PASS: TestRealJailer`, sem SKIP, e saída zero. O teste passa pelo
jailer real, exec do Firecracker, GET /version pelo Unix socket esperado,
versão 1.17.0, Stop, reap e cleanup. Uma falha ou timeout exige inspeção dos
recursos pendentes; não executar remoções globais para esconder resíduos.
Readiness da API não comprova guest iniciado: nenhum kernel/rootfs ou ação
InstanceStart faz parte deste smoke.

O argv atual seleciona cgroups v2 sem propriedades. No código da versão fixada,
o jailer move o processo ao cgroup pai se este existir; não cria um cgroup
por instância nessa modalidade. Não há cgroup novo por instância a remover
neste smoke. Isso não comprova limites por sandbox de fases futuras.
[Implementação upstream fixada](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs#L194-L248).

### Efeitos e recuperação de falhas do smoke

Diretório de execução: `/home/jurusysadmin/projetos/ju-jail/runner`.
Somente a execução do binário de teste ocorre como root, para as operações do
jailer: namespaces de mount, pivot_root/chroot, criação de devices, chown e
troca para UID/GID dedicado. A compilação permanece sem privilégios.

Recursos temporários: binário em `/tmp/jj-smoke-bin.XXXXXXXX/jailer.test`, base
privada root-owned `/tmp/jj-real-<sufixo>`, workspace `smoke`, cópia do VMM,
device nodes e Unix socket dentro da árvore do jailer. O caminho relativo do
socket é `smoke/firecracker/smoke/root/api.sock` quando o VMM é
`/usr/bin/firecracker`. O jailer faz exec no mesmo PID e o supervisor coleta
esse filho. Mount namespace e descritores são liberados com a saída do processo.
Não há boot, guest NIC, workloads ou alterações persistentes planejadas em
pacotes, contas, serviços, permissões de KVM ou configuração de rede do host.
A seleção condicional de cgroup pai descrita acima pode ocorrer.

Em falha normal, o harness registra Stop inclusive se Start retornar handle com
erro; aguarda reap e cleanup com prazo, verifica ausência do workspace e tenta
remover a base vazia. O trap do shell remove o executável temporário.
Não interpretar um erro de cleanup como sucesso e não repetir o smoke antes
de esclarecer os resíduos da tentativa anterior.

Se houver falha de sinalização, timeout, interrupção ou morte do harness:

1. Guardar o output completo. Identificar a tentativa e seus PIDs/caminhos
   exatos com `ps -eo pid,ppid,stat,args` e inspeção de `/tmp/jj-real-*`.
   Estes padrões servem para localizar, nunca para matar ou remover em massa.
2. Se o harness ainda está vivo, permitir que seu supervisor execute Stop e
   Wait. Não remover o workspace enquanto o VMM estiver ativo. Em I/O de kernel
   não interrompível, não existe garantia de encerramento imediato.
3. Se o harness morreu, o responsável deve verificar a identidade do processo
   remanescente por `/proc/<pid>/exe`, argumentos e associação ao chroot da
   tentativa, evitando PID reutilizado. Somente então enviar TERM e, se
   necessário, KILL ao processo exato, com inspeção limitada por prazo.
   Um shell externo não pode chamar wait para reap de um processo que não é seu
   filho: o novo pai/subreaper deve coletá-lo. Verificar também ausência de zombie.
4. Confirmada a ausência do processo e de mounts ativos associados, inspecionar
   ownership e identidade da base daquela tentativa. O responsável remove
   exclusivamente essa árvore com privilégio, usando o caminho absoluto exato,
   sem wildcard e sem seguir symlinks. Se a identidade foi trocada, preservar
   o recurso estranho e localizar o original antes de qualquer remoção.
5. Confirmar ausência do PID/descendentes associados, workspace e base.
   Persistência de processo, zombie ou mount mantém o smoke reprovado e exige
   diagnóstico do host; uma remoção manual não transforma o teste em PASS.

### Histórico da proposta inicial de artefatos

O [manifesto definitivo](first-boot-artifacts.json) substitui a proposta inicial
descrita nesta seção. Na revisão inicial, foram consultadas documentação, API de
metadados da release, listagem S3 e HEAD dos objetos.

A API oficial da release publica SHA-256 e tamanho do arquivo Firecracker/jailer
1.17.0. O checksum identifica o arquivo tgz; não comprova os bytes dos binários
instalados. Para guests, a listagem do build de CI `20261209-90f750c9a2cf-0`
identifica `vmlinux-6.18.65` (27.947.464 bytes) e `ubuntu-24.04.squashfs`
(98.902.016 bytes). O script fixado de rebuild usa Amazon Linux para o kernel
e Ubuntu 24.04 para a referência; a revisão exata da fonte Amazon Linux desse
objeto ainda precisa de comprovação.

HEAD com checksum habilitado publicou CRC64 e VersionId, mas não SHA-256.
HEAD com os VersionIds explícitos retornou HTTP 403: o acesso público ao objeto
atual não comprova acesso à versão fixada. ETag multipart e CRC64 não são
substitutos de SHA-256. Os campos ausentes permanecem null e bloqueiam uso;
as URLs datadas são candidatas e não serão consumidas sem digest confiável.
Não há seleção dinâmica por latest.

A [verificação posterior](first-boot-artifacts.md) registrou os SHA-256 dos
objetos e mediu o hash do ext4 derivado. O PM aprovou o manifesto para
desenvolvimento e validação controlada.

Fontes: [metadados oficiais da release](https://api.github.com/repos/firecracker-microvm/firecracker/releases/tags/v1.17.0),
[listagem do build](https://s3.amazonaws.com/spec.ccfc.min?list-type=2&prefix=firecracker-ci/20261209-90f750c9a2cf-0/x86_64/),
[receita fixada](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/resources/rebuild.sh).

O futuro Sandbox Manager continua responsável por ocultar preparação de
artefatos, layout do chroot, configuração do VMM, ownership, boot, rollback,
shutdown e cleanup. A interface do supervisor permanece intacta. Ubuntu é a
referência inicial; Alpine e imagens Python/Node ficam para avaliação posterior.
O recorte e a estimativa definitivos de First MicroVM Boot serão apresentados
somente após PASS manual do smoke, integridade verificável dos artefatos e gates
aprovados. O recorte do primeiro boot ainda era preliminar nessa revisão; não há início
de implementação autorizado.

## Kernel e rootfs para o primeiro boot

A política fixada em v1.17.0 lista guests 5.10, 6.1 e 6.18. Recomenda-se
**6.18 microVM da Amazon Linux**, com configuração correspondente à arquitetura
e ao mesmo código-fonte; a política não garante aplicar essas configs a Linux
upstream arbitrário. Em x86_64, preferir vmlinux; bzImage é aceito nessa versão,
mas adiciona descompressão. Rootfs em ext4 precisa de suporte embutido no kernel,
assim como virtio-blk/transporte e os requisitos de boot da configuração.
Preservar console para evidência inicial e virtio-vsock para o futuro agente.
[Política de kernels](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/kernel-policy.md),
[formatos e receita](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/rootfs-and-kernel-setup.md).

| Opção | Reprodutibilidade e tamanho | Compatibilidade, segurança e evolução |
| --- | --- | --- |
| Kernel/rootfs de referência Firecracker | Melhor ponto de comparação com os testes upstream. Fixar chave do artefato, versão, config e SHA-256; nunca selecionar latest. O getting-started cria ext4 de 1 GiB: capacidade lógica, não tamanho comprimido ou ocupado. Não medido localmente. | Ubuntu de CI reduz variáveis do primeiro boot; glibc facilita futuros pacotes Python/Node nativos. Imagens de demonstração não são imagens de produção: revisar serviços, credenciais, atualizações e manifesto antes de distribuição. Agente Go pode ser incorporado ao init posteriormente. |
| Linux mínimo + BusyBox | Menor composição potencial; tamanho depende de applets, libc, init e filesystem. Exige receita fixada de fontes, toolchain e config. Reprodutibilidade bit a bit também exige controlar UUID, timestamps e metadados do filesystem. | Superfície reduzida, mas a equipe assume init/PID 1, mounts, sinais, patches e dependências. Excelente para boot mínimo e agente Go estático; Python/Node exigem construir e manter runtimes, bibliotecas e certificados. Maior trabalho para imagens de execução gerais. |
| Alpine Linux | Fixar release estável, pacotes, repositório/snapshot e checksums. Alpine informa aproximadamente 130 MB para instalação mínima em disco; não confundir com minirootfs/container nem com imagem completa incluindo runtimes. | A documentação v1.17.0 inclui receita Alpine/OpenRC em ext4. Minirootfs sozinho não fornece um kernel microVM nem garante init configurado. apk facilita Python/Node; musl exige validar wheels e addons nativos. Agente Go estático ou compilado para musl é simples de incorporar. |
| Jurunense-OS local | Não foram encontrados kernel, rootfs, configs ou receita de imagem guest no repositório inspecionado. Tamanho e reprodutibilidade de guest não avaliáveis. | É aplicação web com Dockerfiles Node/Debian e nginx/Alpine e manifests Kubernetes. Imagens OCI não são artefatos de boot Firecracker. Sem evidência de compatibilidade; não recomendado como base neste momento. Nenhuma alteração realizada. |

Fontes: [getting-started fixado](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/getting-started.md)
(artefatos de demonstração e conversão para ext4),
[Alpine](https://alpinelinux.org/about/) (musl, BusyBox, OpenRC e tamanho publicado),
[Python no repositório estável Alpine](https://pkgs.alpinelinux.org/packages?branch=v3.24&name=python3),
[Node no repositório estável Alpine](https://pkgs.alpinelinux.org/packages?branch=v3.24&name=nodejs).
Evidência local Jurunense-OS: `backend-v2/Dockerfile` e `frontend-v2/Dockerfile`.

Licenciamento: todas as alternativas Linux incluem kernel GPL-2.0 e licenças
por pacote; Firecracker Apache-2.0 não relicencia guest images. BusyBox é GPLv2,
com obrigações de fonte correspondente na distribuição. Alpine/Ubuntu exigem
inventário dos componentes, notices e fontes quando aplicável;
Node inclui MIT e terceiros, Python tem PSF e componentes adicionais. Não
inferir licença única para rootfs ou para eventual guest derivado de Jurunense-OS.
Manter fontes/configs e manifesto das versões efetivamente distribuídas.
[Linux](https://kernel.org/doc/html/next/process/license-rules.html),
[BusyBox](https://busybox.net/license.html),
[Python](https://docs.python.org/3/license.html).

Recomendação: **primeiro boot com kernel 6.18 microVM e Ubuntu de referência
compatível, ambos pinados e verificados**. Evita desenvolver uma distribuição
no mesmo recorte do lifecycle. Avaliar Alpine como base menor das imagens de
execução futuras, com testes dos pacotes nativos necessários. BusyBox permanece
boa alternativa se o PM priorizar minimalismo e aceitar manter o userspace.
Não incluir Python, Node ou Guest Agent agora.

Antes de adquirir artefatos, obter autorização e fechar com o PM a tupla exata:
origem/objeto ou commit, patchlevel, arquitetura, config, receita e checksum
confiável. Um hash calculado depois de baixar sem referência confiável identifica
bytes, mas sozinho não autentica a origem. Nenhum artefato foi adquirido ou
declarado testado neste review; compatibilidade aqui é documental.

O PM aprovou o [manifesto e o recorte do primeiro boot](first-boot-artifacts.md).
O [Sandbox Manager e o smoke manual](first-microvm-boot.md) usam a saída
serial da instância para observar userspace depois de InstanceStart.
