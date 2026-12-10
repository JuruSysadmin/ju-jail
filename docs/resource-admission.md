# Fase 5.2 — admissão local, reservas e TTL

O recorte de admissão local passou no smoke privilegiado da Fase 5.2.
A correção da Fase 5.3 passou na revisão independente e no smoke
pós-correção e foi aceita pelo proprietário.

## Alternativas e escolha

1. **Fila e worker central.** Um worker recebe pedidos, controla capacidade,
   distribui reservas e acompanha expirações. Essa abordagem traz política
   de fila, ordenação e espera, sem necessidade para a admissão local.
2. **Manager local com contabilidade síncrona e evento de liberação.** Uma
   seção crítica curta faz a verificação e a reserva. Cada sandbox admitida
   tem uma única expiração. O supervisor notifica o Manager quando concluir
   a liberação. Essa opção mantém a decisão determinística, permite recusa
   imediata e preserva o ownership existente.

A implementação usa a segunda opção. O operador instancia um Manager para uma raiz
delegada. A chamada de criação passa a ser `Manager.Start` e o handle continua
oferecendo `Wait` e `Stop`. O fluxo de boot atual fica privado para impedir
que consumidores contornem a admissão. Reservas, timers e detalhes de
cgroups permanecem internos. Não há uma segunda API de cleanup.

## Capacidade e admissão

- A configuração do operador define máximo de sandboxes, CPU total em
  millicores inteiros, memória de host total em bytes, TTL padrão e TTL
  máximo. Valores zero, negativos ou incoerentes são rejeitados.
- Cada pedido consome uma vaga, a quota de CPU da sandbox convertida
  proporcionalmente ao período e arredondada para cima em millicores,
  e o limite de memória de **host** da folha, incluindo margem do VMM.
  Nenhuma dessas dimensões admite overcommit.
- O Manager usa uma única raiz delegada e valida o orçamento contra
  limites finitos observáveis de CPU e memória nessa raiz e nos
  ancestrais. O orçamento é configurado explicitamente pelo operador.
  Limites compartilhados com processos ou grupos irmãos podem reduzir a
  capacidade prática. O Runtime contabiliza apenas suas próprias reservas.
  Alterações administrativas posteriores podem restringir o host; o
  operador deve reavaliar o orçamento antes de usar uma nova configuração.
- A especificação, os limites do pedido e o TTL são validados antes de
  reservar. A verificação e o débito das três dimensões são atômicos.
  Excesso gera erro tipado com a dimensão rejeitada, sem adquirir recursos
  de boot, criar fila ou esperar por capacidade. Boot, I/O e cleanup
  acontecem fora do lock.

## Ownership e expiração

- O TTL começa na admissão bem-sucedida, inclui o provisionamento e
  termina a vida da sandbox mesmo se a requisição original já acabou.
  TTL omitido usa o padrão. TTL acima do máximo ou negativo falha na
  validação. Durante o boot, vale o menor prazo entre o TTL e o da
  requisição. Depois da entrega, a expiração é independente da requisição.
- A reserva cobre provisionamento, execução, encerramento e cleanup
  pendente. Uma falha anterior à aquisição pode devolver a reserva assim
  que ficar provado que não há recursos. Uma falha com handle retém a
  reserva. Se houve aquisição, só há crédito quando o supervisor confirma
  a liberação completa, inclusive se ela ocorrer após o retorno de um
  `Stop` com timeout ou sem um consumidor esperando. Se o reap ocorrer
  durante provisionamento ou envio de shutdown, a reserva também aguarda
  a conclusão da operação que ainda pode acessar o socket daquele ID.
- O crédito é idempotente e ocorre exatamente uma vez. A notificação de
  liberação também cancela o timer. Se o timer disparar enquanto
  `Stop` já está em andamento, a terminação compartilha o mesmo
  supervisor e mantém o prazo da Fase 4.1.
- A expiração solicita um encerramento com prazo próprio pelo `Stop`
  existente. Uma tentativa que termina com cleanup pendente mantém
  ownership e reserva. O Manager mantém o handle acessível por `Lookup(id)`, inclusive quando
  `Start` devolve handle com erro ou o chamador abandona a operação. Para
  recuperar um cleanup pendente, recupere o handle pelo ID e chame `Stop`
  com um novo prazo. `Wait` preserva o resultado da saída do VMM.
  Não há renovação de TTL, persistência ou recuperação após reinício.

## Consistência de liberação na Fase 5.3

A revisão reproduziu uma corrida de lifecycle com um servidor Unix que
mantém a resposta de `CtrlAltDel` bloqueada. O supervisor já havia feito
reap e cleanup quando `Wait` retornou `Released=true`. O Manager ainda
reservava o ID e a capacidade para proteger o socket até a requisição
terminar. Uma nova admissão falhava, e a mesma saída limpa podia ser
classificada como inesperada até chegar o HTTP 204. A reprodução com
`-race` falhou pelas assertions, sem diagnóstico de acesso concorrente
à memória.

Os pontos de linearização são:

- **Admissão.** A inserção da reserva e o débito das três dimensões
  acontecem sob o lock do Manager.
- **Reap e cleanup físico.** O supervisor registra o resultado do único
  `Wait` do processo e sinaliza `Done`. Após remover workspace e cgroup
  e fechar os descritores, o worker notifica o Manager fora do lock do
  supervisor. A tentativa continua em andamento até a notificação retornar,
  quando o supervisor publica o resultado do cleanup.
- **Liberação da sandbox.** Após o cleanup físico e o fim das operações
  que ainda possam usar o ID, o Manager remove a entrada, devolve a
  capacidade, cancela a expiração e fecha o canal de conclusão sob seu
  lock. Uma falha anterior à aquisição também devolve a reserva quando
  termina o provisionamento. O canal já existe durante o provisionamento
  e seu fechamento fica visível aos observadores que chegam depois.
- **Observação.** `Stop` e `Wait` só retornam `Released=true` após
  observar a conclusão do supervisor e do Manager. A classificação do
  exit considera o resultado de `CtrlAltDel` depois dessa conclusão.
  Se o prazo expirar antes, a observação preserva o resultado do
  processo e indica liberação pendente. `Lookup(id)` mantém acesso ao
  handle enquanto a reserva estiver ativa.

A verificação local usa canais para ordenar requisição HTTP, reap,
notificação, resposta e nova admissão. O smoke manual da Fase 5.2
passou em hardware real, com `TestRealFirstBoot` em 8,16 s e
`TestRealResourceAdmission` em 54,59 s. No smoke pós-correção da Fase
5.3, os dois testes passaram em 7,90 s e 53,35 s, respectivamente.
A unidade transitória `ju-jail-admission-I3nxIKkF.service` encerrou com
código zero em 61,314 s. A execução confirmou reap, cleanup, integridade
da imagem base e nova admissão após `Released`.

## Verificação

1. Testar o ledger e a validação em Go, com concorrência sincronizada e
   casos de capacidade suficiente, excesso individual de vagas/CPU/memória,
   arredondamento, cancelamento e rollback com ou sem handle.
2. Testar o lifecycle com expiração e liberações controladas. Confirmar
   que não há devolução prematura nem dupla, inclusive após `Stop` com
   timeout, concorrência entre expiração e `Stop`, e sucesso assíncrono do
   cleanup. Verificar cancelamento dos timers e conclusão das rotinas
   controladas sem sleeps usados como sincronização.
3. Executar smoke opt-in em uma unidade systemd transitória dedicada.
   Reusar os binários e artefatos aprovados. Admitir duas sandboxes
   simultâneas, recusar uma terceira por capacidade, expirar uma
   automaticamente, observar liberação completa e admitir a próxima.
   Verificar remoção de folhas e workspaces e integridade da imagem base.
   O smoke pós-correção da Fase 5.3 passou em hardware real.
4. Rodar `go vet ./...`, `go test -shuffle=on -count=1 ./...`,
   `go test -race -count=1 ./...`, repetições com race e shuffle,
   `make antislop`, `make security`, `make integration`, `make check` e
   `GOOS=darwin GOARCH=arm64 go build ./...`.

A implementação fica em `internal/sandbox` com a cooperação mínima do
supervisor para observar a liberação. O recorte é de um único processo
Runtime e de uma raiz delegada. A Fase 6 mantém seu escopo separado.

## Smoke privilegiado manual

Execute com Go 1.27.5 no `PATH`, em Linux x86_64 com KVM e systemd com
`DelegateSubgroup=`. Use Firecracker e jailer oficiais v1.17.0, UID/GID
dedicados 943 e os artefatos do
[manifesto aprovado](first-boot-artifacts.json). Os caminhos abaixo são
os deste host. Em outro host, aponte para os arquivos correspondentes do
manifesto. Reserve espaço em `/var/lib` para duas cópias de rootfs de
1 GiB e os arquivos auxiliares.

A compilação ocorre sem privilégios. O comando manual com `sudo` cria
uma unidade transitória própria, delega `cpu memory pids` e habilita
esses controllers somente na raiz da unidade depois de conferir a
delegação e o subgrupo do processo. O systemd recolhe a unidade ao final.
O runtime cria e remove as folhas por sandbox e os workspaces temporários
sob `/var/lib`.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
(
  set -eu
  export GOTOOLCHAIN=local
  export GOPROXY=file:///home/jurusysadmin/go/pkg/mod/cache/download
  test "$(go env GOVERSION)" = go1.27.5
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
  unit="ju-jail-admission-${smoke_dir##*.}.service"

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
      exec "$2" -test.run "^(TestRealFirstBoot|TestRealResourceAdmission)$" -test.count=1 -test.v
    ' bash "$unit" "$smoke_dir/sandbox.test" "$manifest" "$kernel" "$rootfs"
)
```

A unidade executa os dois testes sequencialmente. A Fase 5.2 configura duas
vagas, 2.000 millicores e 1 GiB de memória de host no total. Uma sandbox
expira em 45 s contados desde a reserva. O teste aguarda reap e cleanup
sem chamar `Stop` nessa sandbox e admite outra após observar `Released`.

Exija saída zero e `PASS` para `TestRealFirstBoot` e
`TestRealResourceAdmission`. A saída registra boot, associação e os
quatro limites de cada VMM admitido, recusa da terceira solicitação,
expiração automática, reap, remoção das folhas e workspaces, nova admissão
e SHA-256 da imagem base intacto. `SKIP` deixa a validação pendente.

Em caso de falha, preserve a saída e o nome da unidade. Inspecione a
unidade com `systemctl status "$unit"` e `systemd-cgls --unit "$unit"`.
Se ainda estiver ativa, encerre somente essa unidade com
`sudo systemctl stop "$unit"`. Após confirmar ausência de tarefas,
inspecione o workspace `jj-boot-*` daquela execução antes de remover
qualquer resíduo.
