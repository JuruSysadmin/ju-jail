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

O cliente manual com `net/http` cobre nove operações com modelos concretos.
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
| Enviar Ctrl+Alt+Del | PUT | `/actions` | 204 |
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
o chroot do jailer. Campos enum do Swagger (`cpu_template`, `huge_pages`,
`cache_type`, `io_engine`) usam tipos nomeados com constantes; como tipos
string nomeados admitem valores arbitrários, o cliente valida os conjuntos
definidos antes de discar e rejeita valores fora deles com
`ErrInvalidValue`. O `action_type` e o `state` de `/vm` são internos e
fixados pelos métodos. O VMM continua autoridade final sobre combinações
dependentes (p. ex. SMT × vCPUs).

Para chamar o desligamento do guest, `SendCtrlAltDel` envia `SendCtrlAltDel`
pelo mesmo `PUT /actions`; o VMM continua rodando após a chamada e seu ciclo
de vida segue responsabilidade do dono do processo.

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

Um `Client` é seguro para uso concorrente — o `http.Transport` serializa o
acesso ao pool de conexões —, mas o cliente não serializa operações:
mutações concorrentes sobre a mesma microVM podem se intercalar no servidor
sequencial do Firecracker. Coordenar mutações por instância é
responsabilidade do consumidor (o futuro VM Manager), não do cliente HTTP,
que deliberadamente não introduz locks de ciclo de vida.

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

Testes de integração opt-in (`//go:build integration`, executáveis com
`make integration`) lançam o binário Firecracker v1.17.0 instalado — sem
jailer, sem boot de guest e sem privilégios — em socket e workspace
temporários, com kill e `Wait` garantidos em todos os caminhos e nenhum
processo residual. Requisito: binário `firecracker` v1.17.0 no `PATH`.
São validadas com sucesso as operações `GET /`, `GET /version`,
`PUT /machine-config` e `PUT /boot-source`/`PUT /drives/{id}` com arquivos
existentes; start, pause, resume e Ctrl+Alt+Del, bem como configurações
inválidas e arquivos ausentes, têm apenas os caminhos de erro (400 e o
`fault_message` real) validados. Boot completo de microVM continua fora de
escopo (exige kernel/rootfs reais e o fluxo do jailer) e a suíte de
integração não roda na suite unitária nem no CI padrão.

## Supervisão do jailer

`jailer.Start(ctx, config)` valida a configuração antes de reservar um
diretório privado por ID. O operador fornece os caminhos absolutos dos dois
binários e uma base privada preexistente, pertencente ao supervisor. Os
caminhos devem ser canônicos e controlados pelo operador ou por root. O
jailer e o Firecracker devem ser binários compatíveis da versão 1.17.0.
O ID aceita até 64 caracteres ASCII alfanuméricos ou hífens. UID e GID
designam a identidade não privilegiada dedicada ao VMM.

O supervisor reserva `<base>/<id>` com mkdir exclusivo e modo 0700 e usa
esse diretório como `--chroot-base-dir`. O socket `/api.sock` dentro do
chroot corresponde a `<base>/<id>/<nome-do-firecracker>/<id>/root/api.sock`
no host. A validação verifica o limite do endereço Unix. Um ID já existente
impede o startup, inclusive se outra inicialização estiver em progresso.
O cleanup verifica a identidade do diretório e remove sua árvore usando
um descritor da base. Uma troca de identidade é reportada para inspeção.

Os argumentos são passados a `exec.Command` em um vetor fechado. Sem
daemonização ou novo namespace de PID, o jailer faz exec do VMM no mesmo
processo. A opção de cgroup v2 é passada sem parâmetros de criação. O
comportamento de seleção de um cgroup pai existente segue o jailer instalado.
[Contrato do jailer v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/jailer.md)

Após um Start bem-sucedido do sistema operacional, uma goroutine assume
a única chamada a Wait. O processo mantém ownership do workspace até sua
remoção e o fechamento do descritor da base. A readiness consulta a API
1.17.0 com intervalo controlado e timeout. O chamador recebe o processo
quando a API está pronta e a saída ainda não foi observada.

Se startup falhar, Start tenta rollback com os prazos de encerramento,
independentemente do cancelamento do contexto de startup. Quando há processo
ativo ou cleanup pendente ao fim dessa tentativa, Start retorna um
`*Process` junto ao erro. O chamador deve guardar esse handle, observar
Wait e chamar Stop novamente para recuperar os recursos. Se o rollback
terminar, o handle retornado é nil. Depois da entrega bem-sucedida, cancelar
o contexto de startup preserva a vida do processo supervisionado.

### Stop, reap e recuperação de cleanup

Stop envia SIGTERM uma vez e aguarda até ShutdownTimeout ou o cancelamento
do contexto do chamador. Se necessário, tenta SIGKILL. Uma falha de Kill é
retornada imediatamente, com a causa original. Se Kill for aceito, há uma
segunda janela de até ShutdownTimeout para observar reap e cleanup.
O prazo ou cancelamento do contexto do chamador pode encurtar ambas as
janelas. Assim, a espera configurada da chamada é de até duas janelas,
com operações de sinalização e agendamento sujeitas ao sistema operacional.

O retorno de Stop é um retrato do estado observado. `Exit.Exited` indica
que o processo foi reaproveitado pelo sistema via Wait ou que Start não
chegou a iniciar um processo. `Exit.ResourcesReleased` indica que a remoção
do workspace e o fechamento da base terminaram. Um retorno por deadline
usa `context.DeadlineExceeded`, e cancelamento usa `context.Canceled`.
A causa de sinalização ou cleanup é preservada com errors.Join.
Um sinal enviado com sucesso, inclusive SIGKILL, não comprova saída.

Done fecha após o único Wait, antes de o cleanup necessariamente terminar.
Wait limita sua espera pelo contexto e observa também a tentativa de
cleanup em curso, sem iniciar uma nova. O reaper continua supervisionando
o processo quando Stop ou Wait retorna antes da saída. O workspace é
mantido enquanto o processo estiver ativo. Saída do processo e liberação
dos recursos podem ser observadas separadamente pelo chamador.

A alternativa adotada é repetir cleanup pendente por Stop, aproveitando
a operação existente. Uma operação pública adicional exigiria que o
consumidor escolhesse entre dois caminhos para liberar a mesma instância.
Cada tentativa de cleanup é serializada dentro do módulo. Chamadas
concorrentes compartilham a tentativa em curso, e chamadas posteriores
podem repetir uma tentativa que falhou. Sucesso libera o descritor e
torna chamadas posteriores inócuas. A recuperação não repete Wait nem
sinaliza um processo já observado como encerrado.

Falhas de remoção preservam o descritor da base e a identidade do workspace.
Cada tentativa confere novamente a identidade. Um workspace substituído
é recusado, e recursos de terceiros são preservados. Cleanup parcial pode
ser retomado. O erro da tentativa corrente é devolvido ao chamador, e uma
recuperação bem-sucedida elimina essa pendência dos retornos posteriores.
O resultado original do processo permanece estável em Code, WaitErr,
Requested e Forced. O código -1 indica saída por sinal.

Uma tentativa de cleanup é executada em uma goroutine supervisionada por
seu canal de conclusão para que I/O lento não imponha espera ilimitada ao
consumidor. Seu deadline limita a espera, sem interromper operações de
filesystem já iniciadas. Não há retries de recuperação em background.
Em erro de Close, o descritor tem estado incerto: o erro é retido e o
descritor não é reutilizado nem fechado novamente. Essa falha permanece
reportada para intervenção. Recuperação após reinício do Runner continua
fora deste contrato.

SIGTERM solicita término do processo. Sua semântica não representa
shutdown do guest.
[Handlers de sinais da versão 1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/vmm/src/signal_handler.rs)

Os testes da Fase 3.2 reproduziram, antes da correção, a falha de recuperar
cleanup após restaurar o workspace original e o bloqueio de Stop após
cancelamento e falha de sinalização. A suíte usa subprocessos reais para
readiness, reap e saída tardia, e callbacks por instância nas fronteiras
de cleanup e Kill para injetar falhas determinísticas. Uma falha real de
SIGKILL em um VMM e um processo em estado de kernel não interrompível
permanecem cenários de ambiente, distintos das falhas controladas nos testes.

### Smoke privilegiado em Linux

O jailer precisa de privilégios para unshare de mount namespace, pivot_root,
chroot, criação de dispositivos, mudança de ownership e troca de UID/GID.
A identidade final precisa conseguir usar KVM no jail. O smoke exige um
host preparado para essas operações, inclusive em relação a mounts, seccomp
e política de dispositivos. Prepare uma sessão administrativa autorizada,
os binários em caminhos confiáveis no PATH e um UID/GID dedicado. Na raiz
do módulo, com esses números já definidos, execute:

```bash
export JU_JAIL_SMOKE_UID JU_JAIL_SMOKE_GID
go test -tags=jailer_integration -run '^TestRealJailer$' -count=1 -v ./internal/jailer
```

O teste cria uma base privada temporária, inicia jailer e VMM, consulta a
versão, termina o processo e verifica a remoção do workspace. Um resultado
SKIP indica falta de privilégios. A suíte comum usa um subprocesso de teste
e HTTP real sobre socket Unix. Em plataformas fora de Linux, Start e Stop
retornam ErrUnsupported. O pacote não expõe comando de boot de microVM.
