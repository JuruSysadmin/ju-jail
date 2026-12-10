// Command runner inicia o serviço ou diagnostica as capacidades do host.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"runner/internal/config"
	"runner/internal/doctor"
	"runner/internal/runner"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		// Encerra após a liberação de recursos em run.
		_, _ = fmt.Fprintf(os.Stderr, "runner: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return runService()
	}
	if len(args) == 1 && args[0] == "doctor" {
		return doctor.Run(os.Stdout)
	}
	return fmt.Errorf("uso: runner [doctor]")
}

func runService() error {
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
