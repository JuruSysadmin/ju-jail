# Artefatos e recorte do primeiro boot

O [manifesto](first-boot-artifacts.json) fixa Firecracker e jailer oficiais
v1.17.0, kernel de CI Amazon Linux microVM 6.18.65+ e Ubuntu 24.04 de
referência x86_64. A configuração aprovada usa 1 vCPU, 256 MiB e nenhuma
interface de rede. A imagem ext4 tem capacidade lógica de 1 GiB.

Os objetos guest foram obtidos por HTTPS do bucket oficial de CI. Tamanho,
VersionId e CRC64-NVME de objeto completo conferiram com os metadados S3.
Os SHA-256 do manifesto foram calculados localmente sobre esses bytes.
O upstream não publicou SHA-256 ou assinatura para esses dois objetos.
As URLs com VersionId explícito retornaram HTTP 403. Em novas aquisições,
verifique o SHA-256 fixado antes de usar os arquivos e aborte se divergir.
O artefato de kernel identifica `6.18.65+` e a receita de CI aponta para
Amazon Linux. A revisão exata do código-fonte usada nesse build de CI
permanece sem atestação. A licença do kernel é GPL-2.0-only e as licenças
do Ubuntu são por componente. O manifesto de pacotes e os avisos
presentes em `/usr/share/doc` permitem rastrear essas licenças. Antes de
redistribuir, preservar os avisos e identificar as fontes correspondentes.
[Objetos de CI](https://s3.amazonaws.com/spec.ccfc.min?list-type=2&prefix=firecracker-ci/20261209-90f750c9a2cf-0/x86_64/).
[Receita upstream](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/resources/rebuild.sh).

A inspeção confirmou kernel ELF x86_64, suporte embutido a ext4, virtio-blk,
virtio-mmio, ACPI e console serial. O ext4 contém `/sbin/init` apontando para
systemd x86_64. A aceitação do boot depende da integração real.
[Política de kernel do Firecracker v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/kernel-policy.md).

## Gerar o ext4

Receita verificada sem privilégios em Linux x86_64 com unsquashfs 4.7.5,
GNU tar 1.35, fakeroot 1.37.2, e2fsprogs 1.47.4 com suporte a tar no
`mke2fs -d` e locale C.UTF-8. O unsquashfs utilizado veio de
`squashfs-tools-4.7.5-1-x86_64.pkg.tar.zst`, com assinatura Arch verificada
antes de extrair o executável. Use os mesmos builds das ferramentas e o
mesmo `mke2fs.conf` para reprodução byte a byte. O bloco exige um diretório
privado novo, com o squashfs baixado da URL do manifesto e as ferramentas
no PATH. Os arquivos de trabalho devem ficar fora do Git.

```bash
set -euo pipefail
sha256sum --check --strict <<'SHA256'
171d30d8d88e51674f5923cd98855b64b7d89225127821699c863e08fc91e01e  ubuntu-24.04.squashfs
c998d64f9b58c2235186f8ee75ba602d1fdb2991d94695fd687ab0e8096b6727  /etc/mke2fs.conf
SHA256
test ! -e rootfs.ext4
fakeroot -- bash -eu -c '
  unsquashfs -no-progress -strict-errors -d squashfs-root ubuntu-24.04.squashfs
  LC_ALL=C.UTF-8 tar --sort=name --numeric-owner --xattrs --xattrs-include="*" \
    --format=pax --pax-option="exthdr.name=%d/PaxHeaders/%f,delete=atime,delete=ctime" \
    -cf rootfs.tar -C squashfs-root .
'
sha256sum --check --strict <<'SHA256'
105374dc8ad0e3b85b7abef80a5267853077ac4608010fdc069da5d9cce32e93  rootfs.tar
SHA256
LC_ALL=C.UTF-8 TZ=UTC SOURCE_DATE_EPOCH=1796787322 E2FSPROGS_FAKE_TIME=1796787322 \
  MKE2FS_CONFIG=/etc/mke2fs.conf mke2fs -q -F -t ext4 -b 4096 -L ju-jail-root \
  -U 9be25158-5879-44bf-99bc-bb22b1885fe9 \
  -E hash_seed=ccdb867c-46ea-4f37-ad93-fbc43ccd633c,lazy_itable_init=0,lazy_journal_init=0 \
  -d rootfs.tar rootfs.ext4 262144
e2fsck -fn rootfs.ext4
sha256sum --check --strict <<'SHA256'
89ebe0c100216b029f14a2feb3caef6e058a893a04f36292d6f8c0803ae7b993  rootfs.ext4
SHA256
```

Duas extrações e conversões independentes produziram o mesmo tar e
ext4. `cmp` confirmou igualdade byte a byte e `e2fsck -fn` passou nas duas
imagens. Os builds locais de referência têm SHA-256
`461e1fd9eac39c12e673042807459985636030d5557319343fc3a6ed4ba1677c`
para unsquashfs e
`0ad4756fd858ee0a3a7fcaa34875af0c1050b9bccaf0d363c242d87d70575657`
para mke2fs. O checksum final detecta diferenças na toolchain ou nos
metadados.

## Recorte aprovado do primeiro boot

Como operador, quero provar que uma microVM local inicia o userspace
Ubuntu com os artefatos aprovados, via Firecracker e jailer, e que seus
recursos são liberados após encerramento ou falha parcial.

- Usar um host Linux x86_64 com KVM e o par oficial v1.17.0. Verificar os
  digests antes de provisionar um workspace exclusivo.
- Reutilizar supervisor e cliente Unix existentes. Configurar uma única
  instância com 1 vCPU, 256 MiB, kernel fixado e cópia por execução do
  ext4 de 1 GiB. Manter a rede desligada.
- Separar readiness do VMM via `GET /version` de boot do guest. Capturar
  o console com buffer e prazo limitados e exigir uma evidência de
  userspace, como o systemd alcançando o alvo normal de boot. Sucesso de
  `InstanceStart` sozinho não satisfaz o critério.
- Encerrar e verificar reap, ausência de órfãos e remoção dos recursos
  exclusivos. Cobrir falha após provisionamento parcial e resultado
  indeterminado de mutação sem reenviar a operação automaticamente.
- Validar com testes sem privilégios, `make check` e integração real
  opt-in. O PM aprovou o recorte e o manifesto para validação controlada.

O Sandbox Manager mantém preparação de artefatos, layout do chroot,
configuração, ownership, boot, rollback, shutdown e cleanup dentro do
runtime. Guest Agent, workloads, imagens adicionais, registry e API pública
ficam fora desta história.
