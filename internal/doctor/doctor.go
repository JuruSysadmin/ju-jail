// Package doctor verifica os pré-requisitos do Runner no host.
package doctor

import (
	"encoding/json"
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
func Run(w io.Writer, asJSON bool) error {
	results := []result{
		platform(),
		{name: "CPU", detail: fmt.Sprintf("%d CPUs lógicas disponíveis ao processo", runtime.NumCPU())},
	}
	results = append(results, hostChecks()...)
	return report(w, results, asJSON)
}

func platform() result {
	r := result{name: "Plataforma", detail: runtime.GOOS + "/" + runtime.GOARCH}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		r.err = errors.New("requer Linux amd64 ou arm64")
	}
	return r
}

// reportCheck é a representação de saída. Ela expõe ao encoder apenas
// os dados do relatório, preservando os campos privados de result.
type reportCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type hostReport struct {
	OK     bool          `json:"ok"`
	Checks []reportCheck `json:"checks"`
}

func report(w io.Writer, results []result, asJSON bool) error {
	checks := make([]reportCheck, 0, len(results))
	var failures int
	for _, r := range results {
		check := reportCheck{Name: r.name, OK: r.err == nil, Detail: r.detail}
		if r.err != nil {
			failures++
			check.Detail = r.err.Error()
		}
		checks = append(checks, check)
	}

	output := hostReport{OK: failures == 0, Checks: checks}
	var err error
	if asJSON {
		err = json.NewEncoder(w).Encode(output)
	} else {
		err = writeText(w, output.Checks)
	}
	if err != nil {
		return fmt.Errorf("escrever relatório do doctor: %w", err)
	}
	if failures > 0 {
		return fmt.Errorf("doctor encontrou %d verificação(ões) obrigatória(s) com falha", failures)
	}
	return nil
}

func writeText(w io.Writer, checks []reportCheck) error {
	for _, check := range checks {
		status := "OK"
		if !check.OK {
			status = "FALHA"
		}
		if _, err := fmt.Fprintf(w, "%s %s: %s\n", status, check.Name, check.Detail); err != nil {
			return err
		}
	}
	return nil
}
