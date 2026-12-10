// Package doctor verifica os pré-requisitos do Runner no host.
package doctor

import (
	"errors"
	"fmt"
	"io"
	"runtime"
)

type result struct {
	name   string
	detail string
	err    error
}

// Run escreve os resultados de todas as sondagens e sinaliza falhas obrigatórias.
func Run(w io.Writer) error {
	results := []result{
		platform(),
		{name: "CPU", detail: fmt.Sprintf("%d CPUs lógicas disponíveis ao processo", runtime.NumCPU())},
	}
	results = append(results, hostChecks()...)
	return report(w, results)
}

func platform() result {
	r := result{name: "Plataforma", detail: runtime.GOOS + "/" + runtime.GOARCH}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		r.err = errors.New("requer Linux amd64 ou arm64")
	}
	return r
}

func report(w io.Writer, results []result) error {
	var failures int
	for _, r := range results {
		line := "OK " + r.name + ": " + r.detail
		if r.err != nil {
			failures++
			line = "FALHA " + r.name + ": " + r.err.Error()
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return fmt.Errorf("escrever relatório do doctor: %w", err)
		}
	}
	if failures > 0 {
		return fmt.Errorf("doctor encontrou %d verificação(ões) obrigatória(s) com falha", failures)
	}
	return nil
}
