// Command runner inicia o serviço ou diagnostica as capacidades do host.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"runner/internal/config"
	"runner/internal/doctor"
	"runner/internal/runner"
)

const doctorUsage = "Uso: runner doctor [--json | --help]\n" +
	"  --json  escreve o relatório em JSON\n" +
	"  --help  exibe esta ajuda\n"

func main() {
	if handled, err := localMode(os.Args[1:]); handled {
		if err == nil || errors.Is(err, flag.ErrHelp) {
			return
		}
		slog.New(slog.NewTextHandler(os.Stderr, nil)).ErrorContext(context.Background(), "local api stopped", "error", err)
		os.Exit(1)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, runService, doctor.Run))
}

func run(args []string, stdout, stderr io.Writer, serve func() error, inspect func(io.Writer, bool) error) int {
	code, err := dispatch(args, stdout, serve, inspect)
	if err != nil {
		if _, writeErr := fmt.Fprintln(stderr, "runner:", err); writeErr != nil {
			return 1
		}
	}
	return code
}

func dispatch(args []string, stdout io.Writer, serve func() error, inspect func(io.Writer, bool) error) (int, error) {
	if len(args) == 0 {
		if err := serve(); err != nil {
			return 1, err
		}
		return 0, nil
	}
	if args[0] != "doctor" {
		return 2, errors.New("uso: runner [doctor [--json | --help]]")
	}

	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "escreve o relatório em JSON")
	err := flags.Parse(args[1:])
	if errors.Is(err, flag.ErrHelp) {
		if _, err := io.WriteString(stdout, doctorUsage); err != nil {
			return 1, fmt.Errorf("escrever ajuda do doctor: %w", err)
		}
		return 0, nil
	}
	if err != nil {
		return 2, fmt.Errorf("doctor: %w", err)
	}
	if flags.NArg() != 0 {
		return 2, fmt.Errorf("doctor: argumento inesperado %q", flags.Arg(0))
	}
	if err := inspect(stdout, *asJSON); err != nil {
		return 1, err
	}
	return 0, nil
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
