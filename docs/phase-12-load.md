# Concorrência e exaustão na Fase 12

A suíte local usa barreiras de sincronização para manter a capacidade
ocupada durante as rajadas. Os testes cobrem três fronteiras.

| Fronteira | Carga e verificação |
| --- | --- |
| Admissão de VMs | Para cada limite de slots, CPU e memória, duas rajadas de 48 inícios disputam 6 admissões. A primeira termina por cancelamento e a segunda por falha de provisionamento. As duas exigem recusa dos 42 pedidos excedentes e saldo zero após a liberação. |
| Limite HTTP | Com 16 requisições ativas, outras 32 recebem `429 request_limit`. Após o cancelamento da primeira leva, todas as 16 vagas voltam a aceitar requisições. |
| Idempotência | Um provisionamento bloqueado recebe 15 duplicatas simultâneas. Elas recebem `operation_in_progress`. Uma repetição com TTL diferente recebe `idempotency_conflict`. Após o provisionamento, repetir a chave devolve o mesmo resultado e o total de inícios permanece em um. |

```bash
go test -race -count=20 -shuffle=on \
  -run 'TestAdmissionUnderConcurrentLoad|TestIngressRecoversAfterConcurrentSaturation|TestConcurrentCreationReplaysOneResult' \
  ./internal/sandbox ./internal/localapi
```

## Smoke concorrente em KVM

O modo `load` usa o frontend HTTP e o supervisor reais em uma unidade
isolada. Em três rodadas, dispara oito criações em paralelo com duas vagas
de sandbox. Cada rodada exige dois boots bem-sucedidos e seis respostas
`503 capacity`, encerra as sandboxes em paralelo e verifica a remoção dos
cgroups e workspaces. A rodada seguinte verifica o reaproveitamento das
duas vagas. Use os artefatos do [smoke HTTP](phase-8-http-api.md#smoke-manual).

```bash
./scripts/smoke-guest-agent.sh BASE.ext4 VMLINUX DERIVED_IMAGE_DIR load
```

O smoke privilegiado permanece pendente em host com `/dev/kvm`. O
[smoke de recuperação](phase-12-recovery.md#validação-em-kvm) cobre a queda
com `SIGKILL` separadamente. Os testes locais injetam cancelamento e falha
de provisionamento. Ensaios prolongados e a cobertura adversarial mais
ampla ainda fazem parte da fase.
