# Fase 5.1 — limites de recursos por sandbox

Recorte aprovado pelo PM. Enquanto a Fase 5.1
aplica limites individuais, a Fase 5.2 tratará admissão, concorrência
global e expiração.

## Decisão de integração

**A. Configuração nativa com `--cgroup`.** O jailer cria a folha, aplica
valores e associa o processo. No v1.17.0, esse caminho pode habilitar
controllers recursivamente em ancestrais e usa criação que aceita
diretórios existentes. O Runtime ainda teria de provar ownership,
verificar a associação e remover o grupo, inclusive em rollback parcial.
[Implementação de cgroups do jailer v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/cgroup.rs#L348-L456).

**B. Folha e limites gerenciados pelo Runtime, associação feita pelo jailer.**
O supervisor cria exclusivamente uma folha sob uma raiz dedicada e
delegada pelo operador, escreve e relê os quatro limites. A única
integração de lançamento usa `--cgroup-version 2 --parent-cgroup <folha>`
sem `--cgroup`. O jailer associa a si mesmo à folha antes de executar
Firecracker. Como uma folha ausente pode resultar em sucesso no jailer,
o supervisor deve verificar identidade da folha, associação do PID
supervisionado e limites lidos do kernel após readiness, antes de liberar
o fluxo de `InstanceStart`. Uma divergência aciona rollback.
[Contrato do jailer](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/jailer.md#jailer-usage).
[Implementação da associação](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs#L194-L248).

A implementação usa B. A raiz delegada é uma configuração de
infraestrutura, enquanto o consumidor do Sandbox Manager fornece os
limites tipados e observa `Start`, `Wait` e `Stop`. O Runtime modifica
somente as folhas que cria. Configuração do pai, habilitação dos
controllers e delegação ficam a cargo do administrador ou do systemd.
O Runtime exige o mount cgroups v2 unificado em `/sys/fs/cgroup`, a marca
`user.delegate=1` do systemd e sua própria execução em um subgrupo direto
da raiz indicada. A política falha fechada sem essas condições.

## Recorte e critérios

- Validar quota e período de CPU em microssegundos, memória do host
  e swap em bytes, e limite de tarefas de host. Aplicar `cpu.max`,
  `memory.max`, `memory.swap.max` e `pids.max`. O limite de memória deve
  exceder a RAM configurada no guest para permitir overhead do VMM.
  `pids.max` contabiliza tarefas no host, incluindo threads do VMM.
  Os valores relidos descrevem a folha. Limites dos ancestrais podem
  restringir ainda mais o VMM e o orçamento de um ancestral pode ser
  compartilhado com outras folhas. A memória configurada em Firecracker
  é RAM do guest. O valor de `memory.max` é o limite de memória de host
  cobrada ao cgroup e precisa de margem para o VMM e seus recursos.
- Validar cgroups v2, raiz dedicada, controllers `cpu memory pids`
  habilitados para os filhos e permissões para configuração da folha.
  Configuração insuficiente falha antes de boot. Não habilitar controllers
  no host nem escrever em grupos alheios. Recusar colisões por criação
  exclusiva e preservar as folhas de outras instâncias.
- Integrar folha e workspace ao mesmo ownership do supervisor. Após reap,
  verificar `cgroup.events` com `populated 0` e remover somente a folha
  criada, conferindo identidade. Se houver tarefas, troca de identidade
  ou falha de remoção, manter ownership e permitir nova tentativa via
  `Stop`. Usar remoção de diretório, sem remoção recursiva de grupos nem
  sinalização de processos alheios. `Released` exige workspace e folha
  liberados. Preservar o deadline único da Fase 4.1.
- Verificar falhas e concorrência em testes sem privilégios. O smoke opt-in
  deve validar associação e os quatro valores no kernel, boot, reap,
  remoção da folha e do workspace e integridade da imagem base. Os limites
  de partida do smoke são quota/período de 100.000 µs,
  memória de host de 512 MiB para um guest de 256 MiB, swap zero e
  64 tarefas. São valores de validação manual, não capacidade medida.

## Host inspecionado

O mount cgroup2 tem raiz em `/sys/fs/cgroup`, com `cpu memory pids`
disponíveis e habilitados no nível raiz. A sessão atual está em um
scope gráfico do usuário com `Delegate=no`. A disponibilidade de
controllers na raiz não autoriza gravar nela. Para o smoke, o operador
deverá abrir uma unidade transitória própria com delegação explícita e
manter o processo supervisor em um subgrupo separado. O host usa systemd
262 e suporta `DelegateSubgroup=`. A delegação e as permissões efetivas
da unidade serão verificadas no smoke.
[Delegação no systemd](https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html#Delegate=).
[Contrato de cgroups v2 do kernel](https://docs.kernel.org/admin-guide/cgroup-v2.html).

## Smoke privilegiado manual

A Fase 5.1 foi aprovada tecnicamente pelo PM após a execução privilegiada
na unidade transitória `ju-jail-resource-PZaCSP0W.service`. O
`TestRealFirstBoot` passou em 8.00 s, com saída zero, readiness da API do
VMM em 28.016933 ms e InstanceStart até o alvo multiusuário em 2.784253949 s.
O smoke verificou associação, quatro limites, rollback, reap, remoção da
folha e do workspace e integridade da imagem base. A unidade transitória
também foi removida. São medidas dessa execução. O proprietário aceitou a entrega após validação.

Execute a partir do checkout canônico em Linux x86_64 com KVM, systemd
com suporte a `DelegateSubgroup=`, os binários oficiais instalados e
os artefatos do [manifesto aprovado](first-boot-artifacts.json). Os caminhos
de entrada abaixo são os preparados neste host. Se estiver em outro host,
ajuste-os para os arquivos correspondentes do manifesto. A compilação
ocorre sem privilégios. A chamada manual a `sudo` cria uma unidade
transitória nova com `cpu`, `memory` e `pids` delegados. A linha que habilita
controllers escreve somente na raiz dessa unidade, depois de verificar a
associação do próprio processo e a delegação. O código do Runtime escreve
somente na folha exclusiva que ele cria. A unidade da sessão atual não
é alterada.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
(
  set -eu
  go version
  export GOTOOLCHAIN=local
  export GOPROXY=file:///home/jurusysadmin/go/pkg/mod/cache/download
  manifest="$PWD/docs/first-boot-artifacts.json"
  kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
  rootfs=/tmp/jj-phase4.s5JLCqEh/a.ext4
  test -r "$manifest"
  test -r "$kernel"
  test -r "$rootfs"
  getent passwd 943
  getent group 943
  smoke_dir=$(mktemp -d /tmp/jj-resource-bin.XXXXXXXX)
  trap 'if [ -f "$smoke_dir/sandbox.test" ]; then unlink "$smoke_dir/sandbox.test"; fi; rmdir "$smoke_dir"' EXIT
  go test -c -tags=first_boot_integration -o "$smoke_dir/sandbox.test" ./internal/sandbox
  unit="ju-jail-resource-${smoke_dir##*.}.service"

  sudo /usr/bin/systemd-run --unit="$unit" --slice=system.slice \
    --wait --pipe --collect --service-type=exec \
    --expand-environment=no \
    --property='Delegate=cpu memory pids' --property=DelegateSubgroup=runner \
    -- /usr/bin/bash -euc '
      test "$(/usr/bin/cat /proc/self/cgroup)" = "0::/system.slice/$1/runner"
      test "$(/usr/bin/systemctl show --value -p Delegate "$1")" = yes
      root="/sys/fs/cgroup/system.slice/$1"
      printf "+cpu +memory +pids\n" > "$root/cgroup.subtree_control"
      export JU_JAIL_BOOT_CGROUP_ROOT="$root" JU_JAIL_BOOT_WORK_PARENT=/var/lib
      export JU_JAIL_SMOKE_UID=943 JU_JAIL_SMOKE_GID=943
      export JU_JAIL_SMOKE_JAILER=/opt/ju-jail/firecracker/v1.17.0/jailer
      export JU_JAIL_SMOKE_FIRECRACKER=/opt/ju-jail/firecracker/v1.17.0/firecracker
      export JU_JAIL_BOOT_MANIFEST="$3" JU_JAIL_BOOT_KERNEL="$4" JU_JAIL_BOOT_ROOTFS="$5"
      exec "$2" -test.run "^TestRealFirstBoot$" -test.count=1 -test.v
    ' bash "$unit" "$smoke_dir/sandbox.test" "$manifest" "$kernel" "$rootfs"
)
```

Exigir saída zero e `--- PASS: TestRealFirstBoot`, incluindo a linha que
confirma a associação do Firecracker e os quatro limites. O teste exige
rollback da folha e do workspace após erro intencional, marcador de
userspace, reap, remoção da folha válida e SHA-256 da imagem base intacto.
A validação ocorre antes de o systemd recolher a unidade. Se houver
falha, preserve o output e trate o resíduo pela identidade daquela
tentativa. A unidade transitória limita o escopo do teste. Ela não
autoriza mover tarefas de outros serviços nem remover grupos por padrão.
