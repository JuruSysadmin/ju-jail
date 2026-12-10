package doctor

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestReportCompletesAfterFailedCheck(t *testing.T) {
	var output strings.Builder
	results := []result{
		{name: "KVM", err: errors.New("acesso negado")},
		{name: "jailer", detail: "/usr/bin/jailer"},
	}

	err := report(&output, results, false)
	if err == nil {
		t.Fatal("relatório deveria sinalizar falha")
	}
	if got := output.String(); got != "FALHA KVM: acesso negado\nOK jailer: /usr/bin/jailer\n" {
		t.Errorf("relatório inesperado: %q", got)
	}
}

func TestReportAcceptsPassingChecks(t *testing.T) {
	var output strings.Builder
	err := report(&output, []result{{name: "Cgroups v2", detail: "/sys/fs/cgroup"}}, false)
	if err != nil {
		t.Fatal(err)
	}
}

func TestJSONReportMatchesText(t *testing.T) {
	tests := []struct {
		name    string
		results []result
		want    hostReport
		text    string
	}{
		{
			name:    "success",
			results: []result{{name: "KVM", detail: "API 12"}},
			want: hostReport{
				OK: true,
				Checks: []reportCheck{
					{
						Name:   "KVM",
						OK:     true,
						Detail: "API 12",
					},
				},
			},
			text: "OK KVM: API 12\n",
		},
		{
			name: "failed prerequisite",
			results: []result{
				{name: "KVM", err: errors.New("acesso negado")},
				{name: "jailer", detail: "/usr/bin/jailer"},
			},
			want: hostReport{
				OK: false,
				Checks: []reportCheck{
					{
						Name:   "KVM",
						OK:     false,
						Detail: "acesso negado",
					},
					{
						Name:   "jailer",
						OK:     true,
						Detail: "/usr/bin/jailer",
					},
				},
			},
			text: "FALHA KVM: acesso negado\nOK jailer: /usr/bin/jailer\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var textOut, jsonOut strings.Builder
			if err := report(&textOut, tc.results, false); (err == nil) != tc.want.OK {
				t.Fatalf("estado do relatório textual inesperado: %v", err)
			}
			if got := textOut.String(); got != tc.text {
				t.Errorf("relatório textual = %q, esperado %q", got, tc.text)
			}
			if err := report(&jsonOut, tc.results, true); (err == nil) != tc.want.OK {
				t.Fatalf("estado do relatório JSON inesperado: %v", err)
			}

			var got hostReport
			if err := json.Unmarshal([]byte(jsonOut.String()), &got); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("relatório JSON (-want +got):\n%s", diff)
			}
		})
	}
}
