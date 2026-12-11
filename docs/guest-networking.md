# Fase 7.2 — Network Isolation & Connectivity

A rede das microVMs vem desabilitada. Para habilitar egress, o operador
configura um uplink e um pool IPv4 privado dedicado no Manager. A
sandbox solicita prefixos de destino e um resolvedor DNS IPv4 em sua
política. A execução e o filesystem continuam pelo Guest Agent via
vsock. A API HTTP pública, o SDK, ingress e URLs temporárias pertencem
às fases seguintes.

## Topologia e fronteiras

O jailer entra em um namespace de rede exclusivo antes de iniciar o
Firecracker. A virtio-net usa o TAP dessa instância, concedido apenas às
identidades configuradas do VMM. Um par veth roteado liga o namespace ao
host. Cada lease `/29` tem um segmento `/30` para o guest e outro para
a ligação com o host. O supervisor reivindica o bloco por rota blackhole
exclusiva e instala a rota mais específica ao guest quando a topologia
está pronta. A rota de reserva impede outra aquisição concorrente no
mesmo namespace do host.

A configuração IPv4 estática e o DNS chegam ao kernel aprovado com
`ip=`. Na imagem derivada, `/etc/resolv.conf` aponta para `/proc/net/pnp`
por um link simbólico. Assim, o systemd pode iniciar o Guest Agent sem
montar um arquivo do procfs no namespace da unit. A unit autoriza
AF_INET para workloads e mantém as capabilities necessárias ao Exec.
O perfil offline continua sem dispositivo de rede.

O namespace filtra Ethernet ingress do TAP pelo MAC esperado,
bloqueia tráfego destinado ao próprio namespace e aceita encaminhamento
IPv4 somente nos sentidos e endereços definidos. O host bloqueia
input/output no veth da instância, aplica os filtros de origem, rede
privada, link-local, metadata, destinos conectados e política do
operador, e só permite encaminhamento pelo uplink escolhido. O retorno exige a direção de resposta de um
fluxo iniciado pelo guest no conntrack. O tráfego relacionado é
limitado a ICMP, que permite erros como os de descoberta de MTU.
NAT é aplicado no pós-roteamento,
depois da decisão de encaminhamento. O IPv6 é bloqueado tanto no
namespace quanto nas regras de forwarding e permanece desabilitado
no guest com conectividade. O socket Firecracker continua sendo um
Unix socket privado do jailer.

O operador fornece `net.ipv4.ip_forward=1` no namespace do Runtime,
`/dev/net/tun`, netfilter/nftables e autoriza o supervisor a criar
interfaces e namespaces. O Runtime altera sysctls apenas no namespace
privado que criou. O uplink e o pool são configuração de confiança.
Mantenha o pool fora de redes, rotas e endereços existentes. A reserva
e a verificação de rotas detectam colisões durante a aquisição. Inclua
em `Deny` os prefixos internos roteados da organização que usam espaço
público e mantenha estáveis o uplink e a topologia enquanto houver
sandboxes. As regras dedicadas por instância convivem com o firewall
do host. Políticas do operador ainda podem negar tráfego aprovado
pela sandbox.

O veth do host fica inativo até a instalação das regras. Na saída ou
em falha intermediária, o supervisor remove primeiro o veth de
ownership confirmado, depois o estado de conexão, a tabela nftables,
a rota de reserva e o namespace. A reserva de endereço no Manager e o
ID lógico permanecem ocupados até `Released`. Falha recuperável
mantém o handle e os recursos ainda sob ownership para outro `Stop`.
O Manager continua responsável por TTL, deadlines, admission e
reap. O escopo desta fase é o lifecycle do supervisor em execução.
A reconciliação após morte do processo supervisor pertence ao
hardening.

## Alternativas e pesquisa

Um TAP na rede do host reduziria o provisionamento, mas colocaria a
microVM no mesmo domínio de rede do VMM e tornaria a separação dependente
do firewall global. Bridge L2 compartilhada com CNI exige plugins,
IPAM e regras adicionais de isolamento entre portas. Uma solução com
proxy em userspace acrescentaria um processo e outro contrato de
tráfego. A implementação usa mecanismos nativos e um caminho roteado
por instância com regras próprias. O CNI PTP serviu como referência
de configuração e rollback.

`vishvananda/netlink` v1.3.1 fornece TAP, veth, rotas e conntrack.
`vishvananda/netns` v0.0.5 cria e fixa namespaces por descritor.
`google/nftables` v0.3.0 instala e remove regras por transação.
`mdlayher/netlink` já entra transitivamente pelo nftables e é usado
para limitar os sockets Netlink da biblioteca. Essa composição evita
formatar comandos shell ou implementar Netlink e serialização de regras nftables
no Runtime.
[netlink](https://github.com/vishvananda/netlink/tree/v1.3.1),
[netns](https://github.com/vishvananda/netns/tree/v0.0.5),
[nftables](https://github.com/google/nftables/tree/v0.3.0).

| Referência e código inspecionado | Uso |
| --- | --- |
| Firecracker v1.17.0. [TAP e testes](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/vmm/src/devices/virtio/net/tap.rs), [jailer](https://github.com/firecracker-microvm/firecracker/blob/v1.17.0/docs/jailer.md), [produção](https://github.com/firecracker-microvm/firecracker/blob/v1.17.0/docs/prod-host-setup.md) | TAP com virtio header, `--netns`, contrato preboot e filtros externos ao VMM. |
| Firecracker Go SDK. [Rede](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/ef254567cf5dfd40e096e6e8a7a32c25937463e0/network.go) e [testes](https://github.com/firecracker-microvm/firecracker-go-sdk/blob/ef254567cf5dfd40e096e6e8a7a32c25937463e0/network_test.go) | Comparação de configuração estática e integração CNI. |
| E2B. [Slots](https://github.com/e2b-dev/infra/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/orchestrator/pkg/sandbox/network/slot.go), [testes de conexões estabelecidas](https://github.com/e2b-dev/infra/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/orchestrator/pkg/sandbox/network/firewall_established_test.go), [políticas](https://docs.e2b.dev/network/internet-access) | Veth roteada, isolamento por instância e regras afirmativas de egress. |
| Flintlock. [Serviço de rede](https://github.com/liquidmetal-dev/flintlock/blob/a224969311887a7bede28f3c06959531d4063889/infrastructure/network/network_service.go), [testes de exclusão](https://github.com/liquidmetal-dev/flintlock/blob/a224969311887a7bede28f3c06959531d4063889/core/steps/network/interface_delete_test.go) | Comparação TAP/macvtap e tratamento de interfaces ausentes no cleanup. |
| Kata Containers. [Rede no Agent e testes](https://github.com/kata-containers/kata-containers/blob/006b4553f4506d4a6d500926b695b51f14e6fd47/src/agent/src/network.rs) | Configuração DNS no guest. O kernel aprovado oferece configuração estática suficiente para esta fase. |
| containerd/cgroups. [Manager v2](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager.go) e [testes de remoção](https://github.com/containerd/cgroups/blob/60a28d61f006afe13222016548f48c9d5a6f4289/cgroup2/manager_test.go) | Reap e cleanup de recursos antes da liberação do supervisor. |
| firecracker-containerd. [Networking](https://github.com/firecracker-microvm/firecracker-containerd/blob/6052d721aea61a8cad3c347b0c07504ac95d869c/docs/networking.md) e [testes CNI](https://github.com/firecracker-microvm/firecracker-containerd/blob/6052d721aea61a8cad3c347b0c07504ac95d869c/runtime/cni_integ_test.go) | Comparação de rede dedicada via plugins e testes com múltiplos endpoints. |
| mdlayher/vsock. [Transporte](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock.go) e [testes](https://github.com/mdlayher/vsock/blob/99e1fb723715ee13e0599c0b8d52bb5643b6132d/vsock_test.go) | Guest Agent permanece independente da rede IP. |
| CNI. [Especificação](https://github.com/containernetworking/cni/blob/42e11794c073c4a7f3db324a33d266bdd0344e58/SPEC.md), [PTP](https://github.com/containernetworking/plugins/blob/ffc90356ece48738303ef3ac244f0f3e052f1c58/plugins/main/ptp/ptp.go), [testes nftables](https://github.com/containernetworking/plugins/blob/ffc90356ece48738303ef3ac244f0f3e052f1c58/pkg/ip/ipmasq_nftables_linux_test.go) | ADD/DEL idempotentes, roteamento ponto a ponto e decisão de NAT em tabela separada. |
| [Testes netlink de veth/TAP](https://github.com/vishvananda/netlink/blob/17daef607c6442d47b0565343cf8a69f985a4cb7/link_test.go), [testes nftables de masq e chains](https://github.com/google/nftables/blob/6f574e7fd1b4d07006d1c598cdb9b22789e5e541/nftables_test.go) | APIs selecionadas para manipulação tipada dos recursos nativos. |
| Vercel Sandbox. [Políticas de firewall](https://vercel.com/docs/sandbox/concepts/firewall) | Interface centrada na política declarada pelo consumidor. |

[Linux TUN/TAP](https://docs.kernel.org/networking/tuntap.html),
[Linux IP autoconfiguration](https://docs.kernel.org/admin-guide/nfs/nfsroot.html),
[sysctls do Linux](https://docs.kernel.org/networking/ip-sysctl.html),
[metadados do conntrack no nftables](https://wiki.nftables.org/wiki-nftables/index.php?title=Matching_connection_tracking_stateful_metainformation).

## Socket físico por geração

O ID lógico ainda é a chave de lookup, dos limites, da árvore do
jailer e do cleanup. Cada `jailer.Start` aloca nomes novos para HTTP e
vsock antes de construir os clientes. Os nomes de oito bytes mantêm
o orçamento anterior de `api.sock`. A validação aceita até 107 bytes
no caminho absoluto, reservando o terminador do socket Unix.

O contador `.socket-generation` pertence à base privada do supervisor.
A abertura usa descritor ancorado e rejeita aliases, ownership errado
e registros inválidos. Uma atualização verificada e sincronizada
precede o uso do nome. O arquivo fica na base ao liberar a sandbox.
Preserve-o ao reiniciar um supervisor ou compartilhar a mesma base.
Remover ou substituir esse estado enquanto dials antigos puderem
existir invalida a garantia. Cada geração usa o mesmo endpoint
em readiness, provisionamento e Stop. O vsock recebe o outro nome
da mesma geração. A regressão inicia duas instâncias sucessivas
com o mesmo ID, conecta aos endpoints novos e exige `ENOENT` nos
antigos.

## Smokes

Com Go 1.27.5 ativo, execute a partir de `runner` com os artefatos já
verificados ou construa uma nova derivada. Os dois smokes são opt-in
e o script solicita sudo interativamente. O modo `network` usa
namespace externo isolado com servidor HTTP e DNS de teste. Ele não
ativa forwarding ou faz alterações de firewall no namespace de rede
normal do host.

```bash
base=/tmp/jj-phase4.s5JLCqEh/a.ext4
kernel=/tmp/jj-phase4.s5JLCqEh/vmlinux-6.18.65
image="$(mktemp -d "$HOME/.cache/ju-jail-network.XXXXXXXX")/derived"
scripts/build-guest-image.sh "$base" "$image"
scripts/smoke-guest-agent.sh "$base" "$kernel" "$image" files
scripts/smoke-guest-agent.sh "$base" "$kernel" "$image" network
```

### Verificação local

`make check`, `make integration` com Firecracker v1.17.0, `go vet`,
as builds Linux amd64 e macOS arm64 e a suíte com race e shuffle
passaram. Os cenários selecionados de sockets, TTL, Stop e ownership
passaram em 30 repetições. A revisão independente encontrou os pontos
de validação do contador, identidade da veth e escopo da limpeza de
conntrack, que receberam correções.

Os testes de rede em um user/netns isolado passaram dez vezes com race e
shuffle. Eles criaram TAP, veth, rotas e regras nftables reais. A prova
de tráfego injetou datagramas depois do TAP, verificou SNAT e o
encaminhamento de UDP/53 para o resolvedor e confirmou o bloqueio de
origem IPv4 forjada, destino negado e porta que não era DNS. A prova
também confirmou o retorno de uma resposta pelo NAT reverso e a
rejeição de tráfego externo não solicitado. Os testes
também verificaram exclusão mútua para o bloco de endereço, rollback
de uma veth ainda sem alias e ausência dos recursos depois de Release.

### Resultado dos smokes em KVM

A primeira imagem de rede falhou com `226/NAMESPACE` na unit do Guest
Agent. Com o mesmo runtime e a imagem aprovada da Fase 7.1, `files`
passou em 12,79 s. A imagem corrigida substituiu o bind mount do
resolvedor pelo link simbólico e passou em `e2fsck -fn` e SHA-256.
O digest do ext4 corrigido é
`98a85e2a8edb11a904ce0f3058f3f1fcb901149d286c8305ea072d32907782b5`.

- `TestRealGuestFiles` passou em 12,22 s com a imagem corrigida
  (`ju-jail-guest-6C3xVLz6.service`, `0/SUCCESS`).
  O teste verificou a troca de arquivos, o isolamento de workspaces e
  os sockets por geração após a reutilização dos IDs.
- `TestRealGuestNetwork` passou em 29,79 s
  (`ju-jail-guest-VvsfPeaQ.service`, `0/SUCCESS`). O teste verificou boot offline,
  DNS e egress IPv4 a partir do guest, isolamento entre sandboxes e
  remoção dos links e das regras após reap e reutilização de ID.

Antes da Fase 7.3, a revisão independente conferiu o journal do host,
os resultados registrados e as verificações dos smokes. A imagem
temporária já havia sido removida. `make check` e `make integration`
com Firecracker v1.17.0 passaram novamente no baseline.

Na consolidação, o Runtime passou a abrir uma família por handle Netlink
e a verificar a restauração da namespace da thread antes de reutilizá-la.
O handle de conntrack é adquirido durante o cleanup, após remover o veth.
Se essa aquisição falhar, o supervisor retém a rota, a namespace e a
reserva para nova tentativa de Stop. Os testes de recursos e tráfego em
namespace descartável passaram 10 vezes com race e shuffle após o ajuste.
Os resultados em KVM acima são da revisão anterior do código Netlink.
