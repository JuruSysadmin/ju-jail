package config_test

import (
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"runner/internal/config"
)

// testEnvKeys são as variáveis que Load lê; os testes as isolam uma a uma
// para não depender do ambiente de quem executa a suíte.
var testEnvKeys = []string{
	"RUNNER_LOG_LEVEL",
	"RUNNER_LOG_FORMAT",
	"RUNNER_SHUTDOWN_TIMEOUT",
}

// unsetEnv remove name do ambiente durante o teste e restaura o valor
// original ao final, esteja ele definido ou não.
func unsetEnv(t *testing.T, name string) {
	t.Helper()

	original, existed := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatalf("remover %s do ambiente: %v", name, err)
	}
	t.Cleanup(func() {
		if !existed {
			if err := os.Unsetenv(name); err != nil {
				t.Errorf("remover %s ao restaurar ambiente: %v", name, err)
			}
			return
		}
		if err := os.Setenv(name, original); err != nil {
			t.Errorf("restaurar %s no ambiente: %v", name, err)
		}
	})
}

func TestLoadDefault(t *testing.T) {
	for _, key := range testEnvKeys {
		unsetEnv(t, key)
	}

	got, err := config.Load()
	if err != nil {
		t.Fatalf("Load() sem variáveis: erro inesperado: %v", err)
	}
	want := config.Config{
		LogLevel:        slog.LevelInfo,
		LogFormat:       config.LogFormatText,
		ShutdownTimeout: 10 * time.Second,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Load() sem variáveis (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(want, config.Default()); diff != "" {
		t.Errorf("Default() (-want +got):\n%s", diff)
	}
}

func setConfigEnv(t *testing.T, values map[string]string) {
	t.Helper()
	for _, key := range testEnvKeys {
		if _, set := values[key]; !set {
			unsetEnv(t, key)
		}
	}
	for key, value := range values {
		t.Setenv(key, value)
	}
}

func TestLoad(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want config.Config
	}{
		{
			name: "todas as variáveis válidas",
			env: map[string]string{
				"RUNNER_LOG_LEVEL":        "debug",
				"RUNNER_LOG_FORMAT":       "json",
				"RUNNER_SHUTDOWN_TIMEOUT": "3s",
			},
			want: config.Config{
				LogLevel:        slog.LevelDebug,
				LogFormat:       config.LogFormatJSON,
				ShutdownTimeout: 3 * time.Second,
			},
		},
		{
			name: "apenas o nível",
			env:  map[string]string{"RUNNER_LOG_LEVEL": "warn"},
			want: config.Config{
				LogLevel:        slog.LevelWarn,
				LogFormat:       config.LogFormatText,
				ShutdownTimeout: 10 * time.Second,
			},
		},
		{
			name: "apenas o formato",
			env:  map[string]string{"RUNNER_LOG_FORMAT": "json"},
			want: config.Config{
				LogLevel:        slog.LevelInfo,
				LogFormat:       config.LogFormatJSON,
				ShutdownTimeout: 10 * time.Second,
			},
		},
		{
			name: "apenas o timeout",
			env:  map[string]string{"RUNNER_SHUTDOWN_TIMEOUT": "30s"},
			want: config.Config{
				LogLevel:        slog.LevelInfo,
				LogFormat:       config.LogFormatText,
				ShutdownTimeout: 30 * time.Second,
			},
		},
		{
			name: "nível e formato são case-insensitive",
			env: map[string]string{
				"RUNNER_LOG_LEVEL":  "ERROR",
				"RUNNER_LOG_FORMAT": "JSON",
			},
			want: config.Config{
				LogLevel:        slog.LevelError,
				LogFormat:       config.LogFormatJSON,
				ShutdownTimeout: 10 * time.Second,
			},
		},
		{
			name: "valores vazios voltam ao padrão",
			env: map[string]string{
				"RUNNER_LOG_LEVEL":        "",
				"RUNNER_LOG_FORMAT":       "",
				"RUNNER_SHUTDOWN_TIMEOUT": "",
			},
			want: config.Default(),
		},
		{
			name: "valores só com espaços voltam ao padrão",
			env: map[string]string{
				"RUNNER_LOG_LEVEL":        "   ",
				"RUNNER_LOG_FORMAT":       "\t",
				"RUNNER_SHUTDOWN_TIMEOUT": " ",
			},
			want: config.Default(),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setConfigEnv(t, tc.env)

			got, err := config.Load()
			if err != nil {
				t.Fatalf("Load(): erro inesperado: %v", err)
			}
			if got != tc.want {
				t.Errorf("Load() = %+v, quer %+v", got, tc.want)
			}
		})
	}
}

func TestLoadInvalid(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "nível inválido é rejeitado",
			env:     map[string]string{"RUNNER_LOG_LEVEL": "verbose"},
			wantErr: "RUNNER_LOG_LEVEL",
		},
		{
			name:    "formato inválido é rejeitado",
			env:     map[string]string{"RUNNER_LOG_FORMAT": "xml"},
			wantErr: "RUNNER_LOG_FORMAT",
		},
		{
			name:    "timeout sem unidade é rejeitado",
			env:     map[string]string{"RUNNER_SHUTDOWN_TIMEOUT": "10"},
			wantErr: "RUNNER_SHUTDOWN_TIMEOUT",
		},
		{
			name:    "timeout não numérico é rejeitado",
			env:     map[string]string{"RUNNER_SHUTDOWN_TIMEOUT": "abc"},
			wantErr: "RUNNER_SHUTDOWN_TIMEOUT",
		},
		{
			name:    "timeout zero é rejeitado",
			env:     map[string]string{"RUNNER_SHUTDOWN_TIMEOUT": "0s"},
			wantErr: "RUNNER_SHUTDOWN_TIMEOUT",
		},
		{
			name:    "timeout negativo é rejeitado",
			env:     map[string]string{"RUNNER_SHUTDOWN_TIMEOUT": "-1s"},
			wantErr: "RUNNER_SHUTDOWN_TIMEOUT",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setConfigEnv(t, tc.env)
			_, err := config.Load()
			var envErr *config.EnvError
			if !errors.As(err, &envErr) || envErr.Name != tc.wantErr {
				t.Fatalf("erro = %v, variável esperada %s", err, tc.wantErr)
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*config.Config)
		wantErr bool
	}{
		{
			name:   "padrão é válido",
			mutate: func(*config.Config) {},
		},
		{
			name: "nível fora do conjunto é inválido",
			mutate: func(cfg *config.Config) {
				cfg.LogLevel = slog.Level(99)
			},
			wantErr: true,
		},
		{
			name: "formato vazio é inválido",
			mutate: func(cfg *config.Config) {
				cfg.LogFormat = ""
			},
			wantErr: true,
		},
		{
			name: "formato desconhecido é inválido",
			mutate: func(cfg *config.Config) {
				cfg.LogFormat = config.LogFormat("xml")
			},
			wantErr: true,
		},
		{
			name: "timeout zero é inválido",
			mutate: func(cfg *config.Config) {
				cfg.ShutdownTimeout = 0
			},
			wantErr: true,
		},
		{
			name: "timeout negativo é inválido",
			mutate: func(cfg *config.Config) {
				cfg.ShutdownTimeout = -time.Second
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			tc.mutate(&cfg)

			err := cfg.Validate()
			if tc.wantErr && err == nil {
				t.Errorf("Validate() de %+v = nil, quer erro", cfg)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("Validate() de %+v = %v, quer nil", cfg, err)
			}
		})
	}
}
