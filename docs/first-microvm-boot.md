# Primeiro boot de microVM

## Resultado privilegiado

O operador reportou `TestRealFirstBoot: PASS` em Linux real com os binários
oficiais Firecracker e jailer v1.17.0, UID/GID 943, Ubuntu 24.04 e kernel
6.18.65+. A microVM usou 1 vCPU, 256 MiB, ext4 de 1 GiB e rede desabilitada.

| Observação | Tempo |
| --- | ---: |
| Readiness da API do VMM após preparação dos artefatos | 27.7286 ms |
| Requisição InstanceStart até o systemd atingir multi-user.target | 1.228727678 s |
| Duração total reportada de TestRealFirstBoot | 3.78 s |

São medições de uma única execução. O teste também reportou a remoção do
workspace após uma falha de integridade intencional. O PASS exige boot
observado, reap e liberação do workspace, remoção da base temporária e
revalidação do SHA-256 do ext4 base depois de Stop. O resultado não
diferencia se o guest encerrou por Ctrl-Alt-Del ou se o supervisor precisou
terminar o VMM. O proprietário aprovou a infraestrutura.

O operador repetiu o smoke privilegiado com a correção da Fase 4.1 e
reportou `TestRealFirstBoot: PASS`, incluindo rollback após falha de
integridade. O novo PASS confirma as verificações de shutdown, reap,
liberação do workspace e integridade da imagem base com o prazo corrigido.

| Observação após a Fase 4.1 | Tempo |
| --- | ---: |
| Readiness da API do VMM | 26.066959 ms |
| InstanceStart até o alvo multiusuário do systemd | 1.176393329 s |
| Duração total de TestRealFirstBoot | 3.37 s |

Os tempos são observações dessa execução. Na revisão do contrato, o
manager aplica o prazo antes de entrar na fila, o supervisor recebe o
mesmo deadline e mantém o único reap e o cleanup recuperável. O
`make check` passou, e o proprietário aprovou a correção da Fase 4.1.

O PM aprovou o manifesto e o recorte para validação controlada.
O [manifesto](first-boot-artifacts.json) fixa os hashes e o perfil de guest
x86_64, 1 vCPU, 256 MiB, Ubuntu 24.04, ext4 de 1 GiB e rede desabilitada.
Os hashes guest foram calculados sobre objetos conferidos com metadados do S3.
Faltam assinatura upstream e atestação da revisão exata da fonte do kernel.
Essas limitações de procedência seguem relevantes para produção.

## Contrato do Sandbox Manager

Foram consideradas duas interfaces. A primeira exporia operações de
preparação, configuração, início e observação ao consumidor. Isso exigiria
que cada consumidor coordenasse chamadas e rollback. A opção adotada expõe
`Start`, `Wait` e `Stop` em uma sandbox de primeiro plano. Uma inicialização
bem-sucedida comprova API pronta, InstanceStart confirmado, Running e
userspace observado. `Start` tenta rollback automaticamente diante de
qualquer falha. Se sobrar ownership, retorna também o handle para que
`Stop` possa retomar a mesma limpeza.

O Sandbox Manager usa o supervisor para reservar e remover o workspace, e
usa o cliente existente para todas as chamadas Unix. O supervisor empresta
um `os.Root` da árvore que acabou de reservar e recebe um writer de console.
Os arquivos são copiados e verificados nesse workspace antes de executar o
jailer. O kernel é somente leitura. O ext4 base é aberto apenas para leitura
e o ext4 por instância é gravável apenas pela identidade do VMM.

O stdout exclusivo da instância alimenta um parser com uma linha de 4 KiB.
Depois do envio de InstanceStart, a evidência esperada é uma linha de
status `[  OK  ] Reached target multi-user.target - Multi-User System.`
(ou a forma curta `[  OK  ] Reached target Multi-User System.`). O parser
descarta linhas longas e preserva apenas o instante do marcador.
A espera usa o deadline de boot e observa a saída antecipada do supervisor.

Se a API informar resultado indeterminado em uma mutação, a instância
é encerrada pelo supervisor sem reenviar a chamada. O erro original e os
erros de rollback permanecem acessíveis. Em shutdown após boot, o manager
envia Ctrl-Alt-Del uma vez, dá ao guest um prazo e então usa a terminação
do supervisor se necessário. Chamadas concorrentes a Stop compartilham o
mesmo processo e a mesma tentativa de shutdown. O supervisor é o único
dono de `Wait` do sistema operacional.

## Revisão de aceitação

A interface `Start`, `Wait` e `Stop` concentra preparação, ordem das
requisições e rollback. O consumidor guarda o handle se `Start` retorná-lo
junto de um erro, pois ainda há ownership. O teste registra esse cleanup
antes de verificar o erro. O cancelamento de startup interrompe a espera
e o rollback recebe prazo próprio. O teste de resultado indeterminado
confirma que a mutação não é repetida. Os testes concorrentes cobrem uma
única solicitação de shutdown do guest e a recuperação após falha de
cleanup.

### Prazo de Stop e ownership

A Fase 4.1 corrigiu o caminho em que o VMM já havia saído. Antes, o manager
chamava `Wait(ctx)` para observar o cleanup antes de criar o deadline.
O supervisor também reiniciava a espera após SIGKILL. O teste de regressão
confirmou a ausência de deadline no caminho com cleanup bloqueado.

Agora cada chamada de `Stop` começa com um único orçamento
`min(ShutdownTimeout, prazo do chamador)`. Esse orçamento inclui a fila
de chamadas concorrentes. A tentativa de Ctrl-Alt-Del e a espera pelo guest
usam até metade do tempo restante. O supervisor recebe o mesmo prazo
absoluto para terminar o VMM, observar reap e recuperar cleanup. Se o VMM
já saiu, o manager pula a tentativa de shutdown do guest e entra diretamente
na recuperação do supervisor. Um contexto já cancelado no manager permite
observar o resultado e devolver o cancelamento sem iniciar shutdown.

`Reaped` identifica a coleta do processo. `Released` confirma liberação
completa. Após timeout, o supervisor continua sendo dono do reap e da
tentativa de cleanup em andamento. A chamada pode retornar com
`CleanupPending`; nesse caso, preserve o handle e use `Stop` novamente com
um novo contexto. `Wait` observa o resultado original sem iniciar outra
tentativa. Cada tentativa de cleanup tem um único worker e o prazo de
espera do consumidor não interrompe filesystem I/O já iniciado. A futura
contabilização de recursos deve manter a reserva até observar `Released`,
inclusive após reap ou cancelamento.

`make check` passou na revisão. O smoke valida o perfil controlado de boot.
Execução de workloads não confiáveis em produção está fora desse perfil.

Um comando `runner vm run` foi avaliado. O harness opt-in já oferece o
primeiro plano e possui o handle durante boot e shutdown. Para este marco,
ele é a entrada de desenvolvimento e evita acrescentar um contrato público
de CLI antes da validação em host real.

## Smoke privilegiado manual

No checkout da Fase 5.1, use o [comando com unidade delegada](resource-enforcement.md#smoke-privilegiado-manual).
O bloco abaixo registra o comando da Fase 4.1, anterior ao requisito de
política de recursos para o Sandbox Manager.

Pré-requisitos: Linux x86_64 com KVM e os binários oficiais protegidos por
root. Os arquivos guest devem vir do manifesto e da
[receita aprovada](first-boot-artifacts.md). No host desta revisão, os
artefatos já verificados estão no diretório temporário apontado abaixo.
Em outro host, ajuste `kernel` e `rootfs` para os caminhos absolutos das
mesmas versões. O manager confere o SHA-256 a cada execução.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
(
  set -eu
  go version
  export GOTOOLCHAIN=local
  export GOPROXY=file:///home/jurusysadmin/go/pkg/mod/cache/download
  target=/opt/ju-jail/firecracker/v1.17.0
  kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
  rootfs=/tmp/jj-phase4.s5JLCqEh/a.ext4
  test -r "$kernel"
  test -r "$rootfs"
  findmnt -T /var/lib -no TARGET,OPTIONS
  getent passwd 943
  getent group 943

  smoke_dir=$(mktemp -d /tmp/jj-first-boot-bin.XXXXXXXX)
  trap 'if [ -f "$smoke_dir/sandbox.test" ]; then unlink "$smoke_dir/sandbox.test"; fi; rmdir "$smoke_dir"' EXIT
  go test -c -tags=first_boot_integration -o "$smoke_dir/sandbox.test" ./internal/sandbox

  sudo /usr/bin/env PATH=/usr/bin:/bin \
    JU_JAIL_SMOKE_UID=943 \
    JU_JAIL_SMOKE_GID=943 \
    JU_JAIL_SMOKE_JAILER="$target/jailer" \
    JU_JAIL_SMOKE_FIRECRACKER="$target/firecracker" \
    JU_JAIL_BOOT_MANIFEST="$PWD/docs/first-boot-artifacts.json" \
    JU_JAIL_BOOT_KERNEL="$kernel" \
    JU_JAIL_BOOT_ROOTFS="$rootfs" \
    JU_JAIL_BOOT_WORK_PARENT=/var/lib \
    "$smoke_dir/sandbox.test" -test.run '^TestRealFirstBoot$' -test.count=1 -test.v
)
```

Este é o procedimento usado também para validar a Fase 4.1. O teste
tenta primeiro um provisionamento com digest inválido e exige a
remoção do workspace parcial. Na execução válida, exige boot observado no
console, encerramento, reap e liberação de recursos. Também confere que os
bytes da imagem base continuam intactos. Um PASS exige código zero e
`--- PASS: TestRealFirstBoot`. O log separa o tempo do exec até readiness
da API e o tempo da requisição InstanceStart até o marcador. São observações
daquela execução, não benchmarks.

Nesse host, `/var/lib` permite execução e uso dos devices do jail. As montagens
`/tmp` e `/run` usam `nodev`. Os arquivos de entrada em `/tmp` são lidos e
copiados para a base privada criada pelo teste em `/var/lib`. SIGINT e
SIGTERM cancelam o provisionamento em primeiro plano e acionam rollback.

No caso de falha com resíduo, mantenha o output e siga a
[recuperação do smoke](pre-boot-readiness.md#efeitos-e-recuperação-de-falhas-do-smoke)
para a base exata `/var/lib/jj-boot-*` daquela tentativa. A execução automatizada
sem privilégio reportou SKIP. O resultado privilegiado consta no início
deste documento.
