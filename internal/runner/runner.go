// Package runner concentra o ciclo de vida do serviço.
//
// Na Fase 0 o ciclo de vida é mínimo e honesto: o Runner bloqueia até o
// contexto ser cancelado e então encerra. Nenhuma microVM é gerenciada,
// nenhum processo é iniciado e nenhuma prontidão de Firecracker/KVM é
// afirmada. Componentes futuros (VM Manager, jailer, redes, storage)
// entram atrás deste ciclo de vida, com ownership explícito de recursos.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Runner executa o serviço até o cancelamento do contexto.
//
// O timeout de encerramento limita o contexto sob o qual as etapas de
// shutdown presentes e futuras operam; ele não é um sleep nem mantém o
// processo ativo por polling.
type Runner struct {
	logger          *slog.Logger
	shutdownTimeout time.Duration
}

// New cria um Runner com as dependências explícitas que ele possui.
//
// Logger nil ou timeout menor ou igual a zero são erros de programação do
// chamador e são rejeitados aqui, antes de qualquer goroutine existir.
func New(logger *slog.Logger, shutdownTimeout time.Duration) (*Runner, error) {
	if logger == nil {
		return nil, errors.New("runner: logger não pode ser nil")
	}
	if shutdownTimeout <= 0 {
		return nil, fmt.Errorf("runner: timeout de encerramento deve ser maior que zero, não %s", shutdownTimeout)
	}
	return &Runner{logger: logger, shutdownTimeout: shutdownTimeout}, nil
}

// Run bloqueia até ctx ser cancelado e retorna nil nesse encerramento.
//
// O cancelamento é o caminho normal de parada (SIGINT/SIGTERM no
// entrypoint cancelam o contexto), portanto não é tratado como erro.
// Um contexto já cancelado encerra imediatamente, sem bloquear.
//
// ctx não pode ser nil. Nenhuma goroutine é criada por Run nesta fase.
func (r *Runner) Run(ctx context.Context) error {
	r.logger.InfoContext(ctx, "runner iniciado")

	<-ctx.Done()

	// O contexto de encerramento não herda o cancelamento do pai (ele já
	// foi cancelado), mas herda seus valores, e é limitado pelo timeout
	// configurado: é sob ele que o cleanup futuro deverá operar.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.shutdownTimeout)
	defer cancel()

	r.logger.InfoContext(shutdownCtx, "runner encerrando", "shutdown_timeout", r.shutdownTimeout.String())
	return nil
}
