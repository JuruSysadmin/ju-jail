// Command runner é o ponto de entrada do Runner de microVMs.
//
// Nesta fase (Fase 0) o processo apenas carrega a configuração validada,
// instala o logger estruturado, aguarda SIGINT/SIGTERM e encerra de forma
// previsível. Nenhuma microVM é criada e nenhuma verificação de
// Firecracker/KVM é afirmada sem ser executada de fato.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"runner/internal/config"
	"runner/internal/runner"
)

func main() {
	if err := run(); err != nil {
		// Único ponto do programa que escreve em stderr e chama os.Exit:
		// pacotes internos nunca encerram o processo, apenas retornam erros
		// para que o cleanup em run (defer stop, por exemplo) execute antes.
		_, _ = fmt.Fprintf(os.Stderr, "runner: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("carregar configuração: %w", err)
	}

	logger := newLogger(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, err := runner.New(logger, cfg.ShutdownTimeout)
	if err != nil {
		return fmt.Errorf("inicializar runner: %w", err)
	}

	if err := svc.Run(ctx); err != nil {
		return fmt.Errorf("executar runner: %w", err)
	}
	return nil
}

// newLogger monta o logger a partir da configuração já validada por
// config.Load; logs vão para stderr para manter stdout livre para uma
// eventual interface CLI futura.
func newLogger(cfg config.Config) *slog.Logger {
	options := &slog.HandlerOptions{Level: cfg.LogLevel}

	var handler slog.Handler
	switch cfg.LogFormat {
	case config.LogFormatJSON:
		handler = slog.NewJSONHandler(os.Stderr, options)
	case config.LogFormatText:
		handler = slog.NewTextHandler(os.Stderr, options)
	default:
		// Inalcançável para configurações vindas de config.Load (que valida
		// o formato); o padrão textual é a escolha defensiva.
		handler = slog.NewTextHandler(os.Stderr, options)
	}
	return slog.New(handler)
}
