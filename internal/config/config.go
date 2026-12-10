// Package config define a configuração do Runner.
//
// A configuração é tipada, lida de variáveis de ambiente, validada antes
// de qualquer componente ser inicializado e não depende de estado global
// mutável nem de segredos embutidos no código.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

// LogFormat é o formato de saída do logger estruturado.
type LogFormat string

const (
	// LogFormatText escreve logs legíveis para humanos, um evento por linha.
	LogFormatText LogFormat = "text"
	// LogFormatJSON escreve um objeto JSON por evento, para consumo por máquinas.
	LogFormatJSON LogFormat = "json"
)

const (
	envLogLevel        = "RUNNER_LOG_LEVEL"
	envLogFormat       = "RUNNER_LOG_FORMAT"
	envShutdownTimeout = "RUNNER_SHUTDOWN_TIMEOUT"

	defaultShutdownTimeout = 10 * time.Second
)

// Config reúne os parâmetros operacionais do processo.
//
// Valores construídos diretamente (sem Load) devem ser conferidos com
// Validate antes do uso: o tipo, sozinho, não garante os invariantes.
type Config struct {
	LogLevel        slog.Level
	LogFormat       LogFormat
	ShutdownTimeout time.Duration
}

// Default retorna a configuração usada quando nenhuma variável está definida.
func Default() Config {
	return Config{
		LogLevel:        slog.LevelInfo,
		LogFormat:       LogFormatText,
		ShutdownTimeout: defaultShutdownTimeout,
	}
}

// EnvError identifica a variável que falhou na validação.
type EnvError struct {
	Name string
	Err  error
}

func (e *EnvError) Error() string { return e.Name + ": " + e.Err.Error() }
func (e *EnvError) Unwrap() error { return e.Err }

// Load lê RUNNER_LOG_LEVEL, RUNNER_LOG_FORMAT e RUNNER_SHUTDOWN_TIMEOUT do
// ambiente e devolve a configuração validada.
//
// Variável ausente ou vazia (apenas espaços) mantém o valor padrão
// documentado em Default. Valor presente e inválido é rejeitado com um
// erro que nomeia a variável; nenhum valor inválido é aceito em silêncio.
func Load() (Config, error) {
	cfg := Default()

	if raw, ok := lookupEnv(envLogLevel); ok {
		level, err := parseLogLevel(raw)
		if err != nil {
			return Config{}, &EnvError{Name: envLogLevel, Err: err}
		}
		cfg.LogLevel = level
	}

	if raw, ok := lookupEnv(envLogFormat); ok {
		format, err := parseLogFormat(raw)
		if err != nil {
			return Config{}, &EnvError{Name: envLogFormat, Err: err}
		}
		cfg.LogFormat = format
	}

	if raw, ok := lookupEnv(envShutdownTimeout); ok {
		timeout, err := parseShutdownTimeout(raw)
		if err != nil {
			return Config{}, &EnvError{Name: envShutdownTimeout, Err: err}
		}
		cfg.ShutdownTimeout = timeout
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate verifica os invariantes de configuração.
//
// Deve ser chamado sobre qualquer Config construída fora de Load. Nível
// de log fora de debug/info/warn/error, formato diferente de text/json e
// timeout menor ou igual a zero são rejeitados.
func (cfg Config) Validate() error {
	switch cfg.LogLevel {
	case slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError:
	default:
		return fmt.Errorf("config: nível de log inválido %d: use debug, info, warn ou error", cfg.LogLevel)
	}

	switch cfg.LogFormat {
	case LogFormatText, LogFormatJSON:
	default:
		return fmt.Errorf("config: formato de log inválido %q: use text ou json", cfg.LogFormat)
	}

	if cfg.ShutdownTimeout <= 0 {
		return fmt.Errorf("config: timeout de encerramento deve ser maior que zero, não %s", cfg.ShutdownTimeout)
	}
	return nil
}

// lookupEnv devolve o valor de name já aparado. Ausente ou vazio após o
// trim significa "usar o padrão", nunca um valor inválido acidental.
func lookupEnv(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	if !ok {
		return "", false
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	return value, true
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(raw) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("nível de log inválido %q: use debug, info, warn ou error", raw)
	}
}

func parseLogFormat(raw string) (LogFormat, error) {
	switch format := LogFormat(strings.ToLower(raw)); format {
	case LogFormatText:
		return LogFormatText, nil
	case LogFormatJSON:
		return LogFormatJSON, nil
	default:
		return "", fmt.Errorf("formato de log inválido %q: use text ou json", raw)
	}
}

func parseShutdownTimeout(raw string) (time.Duration, error) {
	timeout, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("timeout de encerramento inválido %q: %w", raw, err)
	}
	if timeout <= 0 {
		return 0, fmt.Errorf("timeout de encerramento deve ser maior que zero, não %s", timeout)
	}
	return timeout, nil
}
