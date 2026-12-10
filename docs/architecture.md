# Arquitetura do Runner

O entrypoint mantém o ciclo de vida do serviço e o subcomando `doctor`.
A Fase 2 adiciona o cliente `internal/firecracker` para um VMM que já
escuta num socket Unix conhecido. O serviço do Runner ainda não aciona
o cliente nem provisiona microVMs.

## Contrato Firecracker

A referência é o [Swagger 2.0 do Firecracker v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/firecracker/swagger/firecracker.yaml),
no commit `95f868c8e345b1cc8faccd1a3c910b4989dc3f58`.
O arquivo `src/firecracker/swagger/firecracker.yaml` tem SHA-256
`473a0a392927b407834b341bf5fbc7925524fedaf9d925e1bbbafb6a1f48c671`.
Os binários Firecracker e jailer inspecionados reportaram v1.17.0.

O cliente manual com `net/http` cobre oito operações com modelos concretos.
A geração Swagger seria útil se a cobertura crescesse a ponto de justificar
manter um gerador e seu código de saída. O SDK arquivado inclui cliente
gerado e orquestração de máquinas, além da superfície necessária nesta fase.
A compatibilidade dos requests e responses é verificada por testes de
contrato contra os métodos, payloads e status da especificação.

| Operação | Método | Caminho | Sucesso |
| --- | --- | --- | --- |
| Descrever instância | GET | `/` | 200 e JSON |
| Ler versão | GET | `/version` | 200 e JSON |
| Configurar máquina | PUT | `/machine-config` | 204 |
| Configurar boot | PUT | `/boot-source` | 204 |
| Configurar drive | PUT | `/drives/{drive_id}` | 204 |
| Iniciar instância | PUT | `/actions` | 204 |
| Pausar instância | PATCH | `/vm` | 204 |
| Retomar instância | PATCH | `/vm` | 204 |

Campos obrigatórios de requests são serializados mesmo com valor zero.
Ponteiros nos campos opcionais distinguem a omissão de valores explícitos.
O VMM valida valores e combinações dependentes da configuração, como
os campos exigidos para cada tipo de drive. Nas respostas de consulta,
campos obrigatórios ausentes ou nulos são tratados como violações do contrato.
O cliente aceita IDs de drive com caracteres URI não reservados ASCII e
rejeita IDs vazios e os segmentos `.` e `..`. O ID do corpo também é usado
no caminho, evitando divergência. Caminhos de kernel, initrd, drive e socket
de backend são interpretados na visão de filesystem do VMM, inclusive sob
o chroot do jailer.

## Transporte e ownership

O chamador cria um `Client` com um caminho absoluto para o socket e dois
timeouts positivos. O timeout de conexão limita o dial. O de requisição
cobre a troca HTTP inteira, incluindo a leitura do corpo. O contexto de
cada chamada pode cancelar a operação ou impor um prazo menor.

Cada cliente possui seu próprio transporte. A autoridade HTTP interna é fixa
e o dial sempre usa o socket Unix configurado. O transporte dispensa proxies,
TLS e redirecionamentos. Toda resposta fecha o body. A leitura é limitada a
1 MiB e os headers a 64 KiB. O cliente mantém até uma conexão ociosa por
30 segundos. O dono chama `CloseIdleConnections` quando terminar de usar
o cliente. Para cancelar uma operação ativa, o chamador cancela seu contexto.

## Falhas e testes

`errors.Is` e `errors.As` preservam a inspeção de causas como socket ausente,
permissão negada, conexão recusada, prazo excedido e cancelamento.
`HTTPError` registra operação, status, mensagem `fault_message` e a causa
quando disponível. O cliente sinaliza separadamente JSON inválido, violações
de contrato e corpos acima do limite. A mensagem de falha da API fica em
`FaultMessage` para inspeção explícita pelo chamador.

Operações mutáveis enviam um corpo sem possibilidade de replay pelo
transporte. `ErrOutcomeUnknown` indica que uma falha de transporte pode
ter ocorrido após a entrega ao VMM. Nesse caso, a ausência de resposta não
confirma que a operação deixou de ocorrer. O cliente não tenta reconciliar
estado ou repetir a operação.

Os testes usam `net.Listen` e `http.Server` sobre sockets temporários com
caminhos curtos para Linux e macOS. A suíte exercita payloads, erros, limites,
cancelamento, timeout, bloqueio de redirects, isolamento de TCP e liberação
de conexões. Ela roda sem KVM, privilégios elevados ou Firecracker instalado.
A fase não inclui teste de boot de uma microVM real.
