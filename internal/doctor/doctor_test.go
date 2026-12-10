package doctor

import (
	"errors"
	"strings"
	"testing"
)

func TestReportCompletesAfterFailedCheck(t *testing.T) {
	var output strings.Builder
	results := []result{
		{name: "KVM", err: errors.New("acesso negado")},
		{name: "jailer", detail: "/usr/bin/jailer"},
	}

	err := report(&output, results)
	if err == nil {
		t.Fatal("relatório deveria sinalizar falha")
	}
	if got := output.String(); got != "FALHA KVM: acesso negado\nOK jailer: /usr/bin/jailer\n" {
		t.Errorf("relatório inesperado: %q", got)
	}
}

func TestReportAcceptsPassingChecks(t *testing.T) {
	var output strings.Builder
	err := report(&output, []result{{name: "Cgroups v2", detail: "/sys/fs/cgroup"}})
	if err != nil {
		t.Fatal(err)
	}
}
