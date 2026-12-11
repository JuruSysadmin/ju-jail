package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"runner/internal/config"
	"runner/internal/localapi"
)

func localMode(args []string) (bool, error) {
	if len(args) == 0 || (args[0] != "api" && args[0] != "supervisor") {
		return false, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return true, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	logger := newLogger(cfg)
	if args[0] == "api" {
		address := flags.String("listen", "127.0.0.1:8080", "literal loopback IP and port")
		socket := flags.String("supervisor-socket", "", "private supervisor Unix socket")
		authMode := flags.String("auth-mode", "", "required: cloudflare-access")
		teamDomain := flags.String("access-team-domain", "", "Cloudflare Access team origin")
		audience := flags.String("access-audience", "", "Cloudflare Access application audience")
		cert := flags.String("tls-cert", "", "PEM certificate for the HTTPS origin")
		key := flags.String("tls-key", "", "PEM private key for the HTTPS origin")
		if err := parseLocalFlags(flags, args[1:]); err != nil {
			return true, err
		}
		return true, localapi.ServeFrontend(ctx, *address, *socket, localapi.FrontendAuth{
			Mode: *authMode, TeamDomain: *teamDomain, Audience: *audience,
			TLSCert: *cert, TLSKey: *key,
		}, logger)
	}
	configPath := flags.String("config", "", "operator-owned JSON configuration")
	if err := parseLocalFlags(flags, args[1:]); err != nil {
		return true, err
	}
	operator, err := localapi.ReadSupervisorConfig(*configPath)
	if err != nil {
		return true, err
	}
	return true, localapi.ServeSupervisor(ctx, operator, logger)
}

func parseLocalFlags(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	return nil
}
