SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c
export GOTOOLCHAIN := local
TOOLS := go tool -modfile=tools/go.mod
ANTISLOP := github.com/JacobJNilsson/anti-slop-go/cmd/antislop@v1.5.0
GO_PACKAGES := ./cmd/... ./internal/...

.PHONY: check test lint format-check antislop vuln security actions integration
check: test format-check lint antislop vuln actions
test:
	go test -race $(GO_PACKAGES)
lint:
	golangci-lint version | grep -F 'version 2.16.0 '
	golangci-lint config verify
	golangci-lint run $(GO_PACKAGES)
format-check:
	for tool in gofumpt goimports; do files="$$($(TOOLS) $$tool -l cmd internal testdata)"; if [[ -n "$$files" ]]; then echo "$$files"; exit 1; fi; done
antislop:
	go run $(ANTISLOP) $(GO_PACKAGES)
	go run $(ANTISLOP) ./testdata/valid
	@log=$$(mktemp); trap 'rm -f "$$log"' EXIT; if go run $(ANTISLOP) -safetyassert ./testdata/invalid >"$$log" 2>&1; then echo 'asserção insegura aceita'; exit 1; fi; cat "$$log"; grep -Eq 'value.go:3:[0-9]+:.*(assert|G01)' "$$log"
vuln:
	$(TOOLS) govulncheck $(GO_PACKAGES)
security: vuln
actions:
	$(TOOLS) actionlint .github/workflows/*.yml
integration:
	go test -tags=integration -count=1 -v -run '^TestIntegration' ./internal/firecracker/
