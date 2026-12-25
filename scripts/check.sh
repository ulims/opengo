#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
export GOWORK=off

if [[ "$#" -gt 1 || ( "$#" -eq 1 && "$1" != "--quick" ) ]]; then
  echo "usage: bash scripts/check.sh [--quick]" >&2
  exit 2
fi

unformatted=$(find . -name .git -prune -o -name '*.go' -type f -print0 | xargs -0 gofmt -l)
if [[ -n "$unformatted" ]]; then
  printf 'Run gofmt on:\n%s\n' "$unformatted" >&2
  exit 1
fi

modules=$(go list -m all)
if [[ "$modules" != github.com/ulims/opengo ]]; then
  printf 'Unexpected module graph for the core:\n%s\n' "$modules" >&2
  exit 1
fi
imports=$(go list -deps -test -f '{{with .Module}}{{.Path}}{{end}}' ./... | sed '/^$/d' | sort -u)
if [[ "$imports" != github.com/ulims/opengo ]]; then
  printf 'Unexpected dependency modules for core packages and tests:\n%s\n' "$imports" >&2
  exit 1
fi

for mod in . integrations/* benchmarks scripts/ci; do
  if [[ -f "$mod/go.mod" ]]; then
    (
      cd "$mod"
      echo "Checking $mod"
      go vet ./...
      go test -count=1 ./...
    )
  fi
done

go -C integrations/i18n run ./cmd/opengo-i18n -check -dir examples/store/locales examples/store

# The clean consumers use a fresh module cache and the candidate module proxy.
go -C scripts/ci run . -version "${OPENGO_RELEASE_VERSION:-v1.1.0}"

if [[ "${1:-}" != "--quick" ]]; then
  go test -run '^$' -fuzz '^FuzzAppendJSONString$' -fuzztime 5s -parallel 2 .
  go -C benchmarks test -run '^$' -bench . -benchmem -benchtime 200ms .
fi
