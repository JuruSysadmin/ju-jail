package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"runner/internal/guest"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	err := guest.Serve(ctx, logger)
	stop()
	if err != nil {
		logger.ErrorContext(ctx, "guest agent stopped", "error", err)
		os.Exit(1)
	}
}
