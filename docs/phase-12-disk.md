# Pressão de disco no host

Cada criação copia o kernel e o rootfs do template para o workspace privado
da sandbox. O rootfs suportado ocupa 1 GiB. O supervisor consulta o espaço
disponível no filesystem do workspace antes de gravar a reserva de
idempotência de uma nova criação. A admissão exige espaço para os dois
artefatos e a cópia do Firecracker, mais 32 MiB de margem do provisionamento
e um piso de 2 GiB. Cópias
admitidas que ainda estão em provisionamento contam contra a mesma capacidade.

Se o filesystem reporta inodes, a criação também exige 128 inodes livres
além de 64 por cópia em provisionamento, incluindo a nova. A recusa retorna
`503 capacity`. A mesma chave de idempotência pode ser reenviada depois de
liberar espaço. Replays de chaves já gravadas e operações sobre sandboxes
existentes continuam disponíveis enquanto o ledger estiver saudável.

O piso de espaço do workspace pode ser ajustado com `min_free_disk_mib`
em `supervisor.json`. Omitir o campo ou usar zero mantém os 2 GiB. As
reservas são contabilizadas pelo supervisor e não alocam blocos no kernel.
Gravações de outros processos, limites de quota e espaço de metadados do
filesystem ainda podem causar `ENOSPC` ou `EDQUOT` após a admissão. Erros
desse tipo durante o provisionamento retornam `503 capacity`. Se o ledger
já gravou a reserva e consegue registrar a falha, use uma chave nova após
liberar espaço, pois a chave original continua devolvendo o resultado gravado.

## Avisos no journal

O supervisor mede o filesystem do workspace e os diretórios de templates
no startup e a cada minuto. Registra uma transição para `low` quando há
10% ou menos de espaço disponível ou 5% ou menos de inodes livres. O
estado `critical` indica que o espaço disponível atingiu o piso configurado
ou que há menos de 192 inodes livres. No workspace, o limiar crítico soma
ao piso espaço para a maior cópia configurada. O log inclui caminho, estado e
contagens. Uma mudança para `ok` registra que a pressão passou.

```bash
journalctl -u ju-jail-supervisor.service --grep='disk capacity'
```

A medição usa os blocos disponíveis sem privilégios e os inodes livres
reportados pelo [Linux](https://www.man7.org/linux/man-pages/man2/statfs.2.html).

## Sincronização de templates

`scripts/sync-template-from-r2.sh` consulta `ContentLength` dos três
artefatos e só inicia a cópia quando o destino tem espaço para todos eles
e mais 2 GiB. O piso desse script pode ser ajustado com `MIN_FREE_DISK_MIB`.
Os downloads ficam em um diretório temporário no mesmo filesystem. Os
arquivos existentes só são substituídos depois que os três downloads
terminam. A publicação troca um arquivo por vez, sob um lock por destino.
Se for interrompida durante essa troca, rode novamente o mesmo build para
restabelecer o conjunto. A margem da sincronização é calculada
separadamente da admissão de VMs. A consulta usa o comando
[AWS CLI `head-object`](https://docs.aws.amazon.com/cli/latest/reference/s3api/head-object.html).
