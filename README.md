# Runner · Fase 0

A raiz deste diretório deve ser a raiz do repositório publicado para que o GitHub descubra o workflow e o Dependabot. Execute `go run ./cmd/runner`. SIGINT ou SIGTERM cancela o contexto do serviço. O processo escreve eventos estruturados em stderr.

| Configuração | Valores | Padrão |
|---|---|---|
| RUNNER_LOG_LEVEL | debug, info, warn, error | info |
| RUNNER_LOG_FORMAT | text, json | text |
| RUNNER_SHUTDOWN_TIMEOUT | duração positiva Go | 10s |

Use Go 1.27.4 e instale golangci-lint com o comando fixado em .github/workflows/ci.yml. Execute `make check`. O módulo tools fixa os utilitários de desenvolvimento. O target antislop executa a CLI standalone no projeto e em dois pacotes de controle. O controle negativo exige um diagnóstico na linha da asserção. A consulta de vulnerabilidades requer acesso à base Go atualizada.

A futura avaliação do module plugin deverá compilar um golangci-lint customizado e repetir os controles com as mesmas regras. O upstream documenta testes com golangci-lint v2.10.1. A execução standalone evita acoplar o bootstrap a essa combinação.
