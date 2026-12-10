package runner_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"runner/internal/runner"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// runWithWatchdog executa Run em uma goroutine e falha o teste se ela não
// retornar logo após o cancelamento, em vez de bloquear a suíte para sempre.
func runWithWatchdog(t *testing.T, r *runner.Runner, ctx context.Context) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("Runner.Run não retornou após o cancelamento do contexto")
	}
	return nil
}

func TestNew(t *testing.T) {
	tests := []struct {
		name    string
		logger  *slog.Logger
		timeout time.Duration
		wantErr bool
	}{
		{
			name:    "válido",
			logger:  discardLogger(),
			timeout: time.Second,
		},
		{
			name:    "logger nil",
			logger:  nil,
			timeout: time.Second,
			wantErr: true,
		},
		{
			name:    "timeout zero",
			logger:  discardLogger(),
			timeout: 0,
			wantErr: true,
		},
		{
			name:    "timeout negativo",
			logger:  discardLogger(),
			timeout: -time.Second,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, err := runner.New(tc.logger, tc.timeout)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("New() = %v, nil; quer erro", r)
				}
				if r != nil {
					t.Errorf("New() com erro devolveu Runner não nil: %v", r)
				}
				return
			}
			if err != nil {
				t.Fatalf("New(): erro inesperado: %v", err)
			}
			if r == nil {
				t.Fatal("New() devolveu Runner nil sem erro")
			}
		})
	}
}

func TestRunAlreadyCancelledContext(t *testing.T) {
	r, err := runner.New(discardLogger(), time.Second)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Contexto cancelado antes de Run começar: deve retornar sem bloquear.
	if err := runWithWatchdog(t, r, ctx); err != nil {
		t.Errorf("Run() com contexto previamente cancelado = %v, quer nil", err)
	}
}

func TestRunCancelWhileRunning(t *testing.T) {
	r, err := runner.New(discardLogger(), time.Second)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	// Nenhum sleep: o cancelamento é o sinal, e o watchdog limita a espera.
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run() = %v, quer nil após cancelamento", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Runner.Run não encerrou após cancelamento durante a execução")
	}
}

func TestRunLogsLifecycle(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	r, err := runner.New(logger, 3*time.Second)
	if err != nil {
		t.Fatalf("New(): %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runWithWatchdog(t, r, ctx); err != nil {
		t.Fatalf("Run(): %v", err)
	}

	out := logs.String()
	if !strings.Contains(out, "runner iniciado") {
		t.Errorf("log de início ausente; saída: %q", out)
	}
	if !strings.Contains(out, "runner encerrando") {
		t.Errorf("log de encerramento ausente; saída: %q", out)
	}
	if !strings.Contains(out, "shutdown_timeout=3s") {
		t.Errorf("log sem o timeout de encerramento configurado; saída: %q", out)
	}
}
