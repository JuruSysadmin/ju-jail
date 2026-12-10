# Firecracker v1.17.0 com jailer no Arch Linux

O smoke privilegiado com o pacote Arch Linux `firecracker 1.17.0-1` falhou
em `exec` com `ENOENT`. O `readelf` do executável instalado mostrou ELF
x86_64 PIE com `PT_INTERP` apontando para `/lib64/ld-linux-x86-64.so.2` e
dependências `libc.so.6` e `libgcc_s.so.1`. O jailer copia o executável,
entra no chroot e só então chama `exec`. O perfil atual do Ju-Jail usa um
Firecracker autocontido e não provisiona o interpretador nem bibliotecas
dinâmicas no chroot. Uma reprodução sem root, em cópia temporária do
executável com `PT_INTERP` apontando para um caminho inexistente, retornou
o mesmo `ENOENT` embora o ELF ainda existisse.
[Código do jailer v1.17.0](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/src/jailer/src/env.rs#L590-L713),
[execve(2)](https://man7.org/linux/man-pages/man2/execve.2.html).

## Obter e verificar a release

A [API oficial da release](https://api.github.com/repos/firecracker-microvm/firecracker/releases/tags/v1.17.0)
identifica o pacote Linux x86_64 (asset `555159508`, 7.464.385 bytes).
O GitHub informa `immutable: false`. A URL fixa a versão, mas a identidade
dos bytes é fixada pelo SHA-256 publicado, conferido antes da extração.
O pacote inclui os dois executáveis, ferramentas auxiliares, símbolos
`.debug`, filtros seccomp, templates de CPU, especificação da API,
`LICENSE`, `NOTICE`, `THIRD-PARTY` e `SHA256SUMS`. A inspeção do pacote
verificado mostrou que ambos os executáveis são ELF x86_64 static PIE,
sem `PT_INTERP` nem `DT_NEEDED`.
[Release v1.17.0](https://github.com/firecracker-microvm/firecracker/releases/tag/v1.17.0),
[perfil suportado pelo jailer](https://github.com/firecracker-microvm/firecracker/blob/95f868c8e345b1cc8faccd1a3c910b4989dc3f58/docs/jailer.md).

Execute em Bash como usuário comum, em um diretório temporário privado.
Guarde o caminho exibido enquanto precisar dos arquivos para a instalação.

```bash
stage=$(mktemp -d)
(
  set -euo pipefail
  cd "$stage"
  curl --fail --show-error --silent --location --proto '=https' \
    --output firecracker-v1.17.0-x86_64.tgz \
    https://github.com/firecracker-microvm/firecracker/releases/download/v1.17.0/firecracker-v1.17.0-x86_64.tgz
  sha256sum --check --strict <<'SHA256'
06094a1108ae9e82aa4c23a775aa92758f53f1175d422270d9d6162cb9ade558  firecracker-v1.17.0-x86_64.tgz
SHA256
  tar -tzf firecracker-v1.17.0-x86_64.tgz
  tar -xzf firecracker-v1.17.0-x86_64.tgz --no-same-owner
  cd release-v1.17.0-x86_64
  file firecracker-v1.17.0-x86_64 jailer-v1.17.0-x86_64
  readelf -h -l -d firecracker-v1.17.0-x86_64 jailer-v1.17.0-x86_64
  printf 'Staging: %s\n' "$stage"
)
```

Use somente staging próprio que tenha passado na verificação. Confira
com `namei -l /opt` e, se já existirem, também os componentes em
`/opt/ju-jail/firecracker`. Cada componente existente deve ser diretório
real, de root e sem escrita para usuários ou grupos não privilegiados.
Se a versão já existir, confira os hashes abaixo antes de reutilizá-la.
Para uma instalação nova, o responsável executa manualmente:

```bash
(
  set -eu
  cd "${stage:?defina o staging verificado}/release-v1.17.0-x86_64"
  sha256sum --check --strict <<'SHA256'
99ad0f5cd0514a88aad0e9ae8cfdb3cc3b4ab9d190e1194602406c786b5de7a5  firecracker-v1.17.0-x86_64
65ef226e96f0ceda55ba643f445801ef2cc0ea667ef67cad8ac4f406c9c8434f  jailer-v1.17.0-x86_64
SHA256
  target=/opt/ju-jail/firecracker/v1.17.0
  sudo install -d -o root -g root -m 0755 /opt/ju-jail/firecracker
  sudo mkdir -m 0755 "$target"
  sudo install -o root -g root -m 0755 firecracker-v1.17.0-x86_64 "$target/firecracker"
  sudo install -o root -g root -m 0755 jailer-v1.17.0-x86_64 "$target/jailer"
  sudo install -o root -g root -m 0644 LICENSE NOTICE THIRD-PARTY "$target/"
  namei -l "$target/firecracker" "$target/jailer"
  cd "$target"
  sha256sum --check --strict <<'SHA256'
99ad0f5cd0514a88aad0e9ae8cfdb3cc3b4ab9d190e1194602406c786b5de7a5  firecracker
65ef226e96f0ceda55ba643f445801ef2cc0ea667ef67cad8ac4f406c9c8434f  jailer
SHA256
)
```

Os hashes individuais foram calculados sobre o conteúdo do arquivo verificado.
O diretório versionado instala somente os executáveis e avisos legais. O pacote
pacman e os binários em `/usr/bin` continuam disponíveis.

## Seleção e diagnóstico

O supervisor recebe caminhos absolutos e canônicos em `jailer.Config.JailerPath`
e `jailer.Config.FirecrackerPath`. O smoke usa `JU_JAIL_SMOKE_JAILER` e
`JU_JAIL_SMOKE_FIRECRACKER` para preencher esses campos. Quando ausentes,
mantém a busca no `PATH`. A validação existente do supervisor exige caminhos
confiáveis para a execução privilegiada.

Para apontar o doctor à instalação oficial, execute com
`PATH=/opt/ju-jail/firecracker/v1.17.0:$PATH go run ./cmd/runner doctor`,
com o Go do projeto já selecionado. O doctor analisa o Firecracker escolhido
com `debug/elf` sem executá-lo. Distingue ausência, ELF inválido, arquitetura
incompatível, presença e ausência de `PT_INTERP`. A ausência de interpretador
atende um pré-requisito do chroot. O smoke valida a execução real. Para
o jailer, o doctor verifica disponibilidade, independentemente da linkagem.

## Repetir o smoke manualmente

Use o host Linux preparado, com UID/GID dedicados previamente definidos.
O smoke usa os caminhos absolutos das cópias verificadas em `/opt`.
Compile como usuário comum e eleve somente a execução do teste.

```bash
cd /home/jurusysadmin/projetos/ju-jail/runner
(
  set -eu
  : "${JU_JAIL_SMOKE_UID:?defina o UID dedicado}"
  : "${JU_JAIL_SMOKE_GID:?defina o GID dedicado}"
  go version
  export GOTOOLCHAIN=local
  export GOPROXY=file:///home/jurusysadmin/go/pkg/mod/cache/download
  target=/opt/ju-jail/firecracker/v1.17.0
  (cd "$target" && sha256sum --check --strict) <<'SHA256'
99ad0f5cd0514a88aad0e9ae8cfdb3cc3b4ab9d190e1194602406c786b5de7a5  firecracker
65ef226e96f0ceda55ba643f445801ef2cc0ea667ef67cad8ac4f406c9c8434f  jailer
SHA256
  "$target/jailer" --version
  "$target/firecracker" --version
  smoke_dir=$(mktemp -d /tmp/jj-smoke-bin.XXXXXXXX)
  trap 'if [ -f "$smoke_dir/jailer.test" ]; then unlink "$smoke_dir/jailer.test"; fi; rmdir "$smoke_dir"' EXIT
  go test -c -tags=jailer_integration -o "$smoke_dir/jailer.test" ./internal/jailer
  sudo /usr/bin/env PATH=/usr/bin:/bin \
    JU_JAIL_SMOKE_UID="$JU_JAIL_SMOKE_UID" \
    JU_JAIL_SMOKE_GID="$JU_JAIL_SMOKE_GID" \
    JU_JAIL_SMOKE_JAILER="$target/jailer" \
    JU_JAIL_SMOKE_FIRECRACKER="$target/firecracker" \
    "$smoke_dir/jailer.test" -test.run '^TestRealJailer$' -test.count=1 -test.v
)
```

O critério é `--- PASS: TestRealJailer` e saída zero. O teste exige
`GET /version` pelo Unix socket, versão 1.17.0, encerramento, reap e remoção
do workspace. Em falha, siga a [recuperação do smoke](pre-boot-readiness.md#efeitos-e-recuperação-de-falhas-do-smoke).
Seccomp e jailer seguem ativos durante o smoke. Nenhum guest é iniciado.
O operador reportou PASS em 0.03s e código de saída 0, com UID/GID 943 e
SHA-256 dos dois executáveis verificados em /opt/ju-jail/firecracker/v1.17.0.
O PM aprovou a Fase 3.3 e a integração privilegiada. Os binários oficiais
static PIE e versionados são o perfil suportado em desenvolvimento e
produção. A Fase 4 aguarda aprovação do manifesto e do recorte.
