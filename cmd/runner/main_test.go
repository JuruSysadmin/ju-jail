package main

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestRunCLI(t *testing.T) {
	type response struct {
		code    int
		stdout  string
		stderr  string
		service bool
		doctor  bool
	}

	tests := []struct {
		name string
		args []string
		want response
	}{
		{
			name: "service",
			want: response{service: true},
		},
		{
			name: "text",
			args: []string{"doctor"},
			want: response{stdout: "text\n", doctor: true},
		},
		{
			name: "json and operational failure",
			args: []string{"doctor", "--json"},
			want: response{
				code:   1,
				stdout: "{\"ok\":false}\n",
				stderr: "runner: falha na sondagem\n",
				doctor: true,
			},
		},
		{
			name: "help",
			args: []string{"doctor", "--help"},
			want: response{stdout: doctorUsage},
		},
		{
			name: "unknown flag",
			args: []string{"doctor", "--bad"},
			want: response{code: 2, stderr: "runner: doctor: flag provided but not defined: -bad\n"},
		},
		{
			name: "invalid flag value",
			args: []string{"doctor", "--json=bad"},
			want: response{code: 2, stderr: "runner: doctor: invalid boolean value \"bad\" for -json: parse error\n"},
		},
		{
			name: "extra argument",
			args: []string{"doctor", "--json", "extra"},
			want: response{code: 2, stderr: "runner: doctor: argumento inesperado \"extra\"\n"},
		},
		{
			name: "unknown command",
			args: []string{"bad"},
			want: response{code: 2, stderr: "runner: uso: runner [doctor [--json | --help]]\n"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr strings.Builder
			var got response
			serve := func() error {
				got.service = true
				return nil
			}
			inspect := func(w io.Writer, asJSON bool) error {
				got.doctor = true
				if asJSON {
					if _, err := io.WriteString(w, "{\"ok\":false}\n"); err != nil {
						return err
					}
					return errors.New("falha na sondagem")
				}
				_, err := io.WriteString(w, "text\n")
				return err
			}

			got.code = run(tc.args, &stdout, &stderr, serve, inspect)
			got.stdout = stdout.String()
			got.stderr = stderr.String()
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(response{})); diff != "" {
				t.Errorf("resposta CLI (-want +got):\n%s", diff)
			}
		})
	}
}
