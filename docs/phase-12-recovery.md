# Recuperação após queda do supervisor

A primeira entrega da Fase 12 encerra processos órfãos e libera recursos
de sandboxes com e sem rede criadas com vínculos de recuperação. O
supervisor só aceita novas requisições depois da reconciliação. As sandboxes interrompidas
perdem o estado do guest e seus IDs continuam consultáveis como `released`
enquanto o ledger os retiver. Criações interrompidas sem resultado gravado
continuam reportando `outcome_unknown` ao repetir a chave de idempotência.

- Antes do provisionamento, o ledger grava o ID da sandbox e o caminho do
  cgroup delegado. O jailer nasce no cgroup da sandbox via
  `clone3(CLONE_INTO_CGROUP)`, disponível desde o Linux 5.7. O Firecracker
  permanece nele após o `exec`. Hosts e perfis de execução precisam
  permitir essa chamada para sandboxes com limites de cgroup.
- No próximo start, sob os locks do workspace e do cgroup delegado, o
  supervisor verifica o inventário. Para cada sandbox elegível, encerra
  os processos ainda presentes via `cgroup.kill` (Linux 5.14 ou superior),
  confirma `populated 0`, remove o cgroup, limpa os recursos de rede e por
  fim remove o workspace. Uma interrupção durante a limpeza permite
  retomá-la no próximo start. O log de recuperação inclui o ID da sandbox.
- Para sandboxes com rede, o supervisor grava `.network-recovery` no
  workspace antes de adquirir a rota, o namespace ou o firewall. O registro
  identifica o boot, o namespace de rede do host, o token de ownership e o
  `/29` reservado. Após o encerramento do Firecracker, o kernel libera o
  namespace privado ao fechar a última referência. O supervisor remove a
  veth pelo alias de ownership, o estado de conexão enquanto a rota ainda
  identifica o dono, a tabela nftables e a rota de reserva. Uma tentativa
  repetida preserva a reserva de um novo dono. A identificação da rota usa
  o realm e as métricas RTT da rota blackhole, com a mesma chave de
  reserva exclusiva para o `/29`. Depois de reboot do host,
  os objetos de rede do kernel do boot anterior já foram liberados.
- Um socket Unix residual do supervisor é substituído quando sua identidade
  confere e a conexão retorna `ECONNREFUSED`. A inicialização preserva um
  socket com listener ativo. O arquivo privado `<socket>.lock` serializa a
  inspeção e a abertura entre supervisores que compartilham o caminho.
- Resíduos de versões sem vínculo de recuperação, registros de rede
  inválidos, mudança de namespace do host no mesmo boot, recursos
  desconhecidos e cgroups com descendentes bloqueiam a inicialização. O
  workspace e o cgroup delegado devem ser exclusivos do supervisor.

## Referências técnicas

O [jailer do Firecracker v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/v1.17.0/src/jailer/src/cgroup.rs)
escreve o próprio PID no cgroup depois que o processo já começou. O
[Firecracker Go SDK](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/main/jailer.go)
expõe essa configuração na montagem dos argumentos do jailer. Para fechar
a janela antes dessa escrita, o Runner usa o descritor de cgroup que Go
expõe para [CLONE_INTO_CGROUP](https://man7.org/linux/man-pages/man2/clone.2.html).

O [containerd/cgroups v3.1.3](https://github.com/containerd/cgroups/blob/v3.1.3/cgroup2/manager.go)
usa `cgroup.kill` e oferece fallback por PID. O Runner exige o recurso
nativo quando há processos a encerrar e usa `cgroup.events` como evidência
de saída. Isso evita enumerar ou sinalizar PIDs cuja identidade pode mudar.
[Documentação de cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html).

O [E2B](https://github.com/e2b-dev/runtime/blob/main/docs/ARCHITECTURE.md)
também tem um cgroup e um namespace por sandbox. O
[firecracker-containerd](https://github.com/firecracker-microvm/firecracker-containerd/blob/main/docs/networking.md)
usa plugins CNI, cuja [especificação](https://github.com/containernetworking/cni/blob/main/SPEC.md#del-remove-container-from-network-or-un-apply-modifications)
exige remoção repetível mesmo quando parte dos recursos já desapareceu.
O Runner mantém seu namespace privado e reutiliza o mesmo cleanup Netlink
do encerramento normal para reconciliar os recursos do host.

## Validação em KVM

Rode o modo `recovery` no mesmo host e com os mesmos artefatos da
[Sandbox HTTP API](phase-8-http-api.md#smoke-manual).

```bash
./scripts/smoke-guest-agent.sh BASE.ext4 VMLINUX DERIVED_IMAGE_DIR recovery
```

O teste cria uma sandbox, envia `SIGKILL` ao supervisor, confirma que o
cgroup da sandbox segue populado e reinicia o supervisor. Antes de criar
outra sandbox, verifica que o cgroup e o workspace anteriores desapareceram.
O ambiente local sem `/dev/kvm` permite compilar o smoke, e o resultado
privilegiado permanece pendente.

O teste de rede sem KVM verifica veth, nftables, liberação da rota e
reexecução após o bloco ser reservado por outro dono com o mesmo realm. Rode em um namespace
de rede descartável com `CAP_NET_ADMIN` e suporte a user namespaces.

```bash
go test -c -tags=network_integration -o /tmp/ju-jail-network.test ./internal/guestnet
unshare --user --map-root-user --net --mount --propagation private \
  env JU_JAIL_NETWORK_TEST=1 /tmp/ju-jail-network.test -test.run '^TestRecoverRecordedNetwork$' -test.v
```

`TestIsolatedNetworkResources` usa também `/dev/net/tun`. Ele encerra com
`SIGKILL` um processo que provisionou a rede, roda a recuperação duas vezes
e reutiliza o mesmo bloco de endereços.
