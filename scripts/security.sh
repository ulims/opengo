#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
export GOWORK=off

modules=(.)
for module in integrations/*; do
  if [[ -f "$module/go.mod" ]]; then
    modules+=("$module")
  fi
done

failures=()
fuzz() {
  local module=$1 package=$2 target=$3 listed
  printf '\nFuzzing %s %s %s\n' "$module" "$package" "$target"
  # go test -fuzz warns but succeeds if the pattern matches no target.
  if ! listed=$(go -C "$module" test -list "^${target}$" "$package") ||
    ! grep -Fxq "$target" <<< "$listed"; then
    printf 'Could not list fuzz target %s\n%s\n' "$target" "$listed" >&2
    failures+=("$module $package $target")
    return
  fi
  if ! go -C "$module" test -run '^$' -fuzz "^${target}$" -fuzztime "${FUZZTIME:-15s}" -parallel 2 "$package"; then
    failures+=("$module $package $target")
  fi
}

case "${1:-}" in
  fuzz)
    fuzz . . FuzzAppendJSONString
    fuzz . . FuzzRouteIsolation
    fuzz . . FuzzEscapedRouteParam
    fuzz . . FuzzMapFormScalar
    fuzz . ./middleware FuzzForwardingPeer
    fuzz . ./websocket FuzzBinaryMessageRoundTrip
    for module in "${modules[@]:1}"; do
      fuzz "$module" . FuzzIntegration
    done
    ;;
  vuln)
    # govulncheck invokes go by name while loading packages. Keep it on the
    # same toolchain used to build the scanner, even with a local override.
    go_root=$(go env GOROOT)
    export GOROOT="$go_root"
    if command -v cygpath >/dev/null; then
      go_root=$(cygpath -u "$go_root")
    fi
    export PATH="$go_root/bin:$PATH"
    export GOTOOLCHAIN=local
    scanner_dir=$(mktemp -d)
    scanner="$scanner_dir/govulncheck$(go env GOEXE)"
    trap 'rm -f -- "$scanner"; rmdir -- "$scanner_dir"' EXIT
    GOBIN="$scanner_dir" go install golang.org/x/vuln/cmd/govulncheck@v1.11.0
    for module in "${modules[@]}"; do
      printf '\nScanning %s\n' "$module"
      if (cd "$module" && "$scanner" ./...); then
        continue
      else
        failures+=("$module (exit $?)")
      fi
    done
    ;;
  *)
    printf 'usage: bash scripts/security.sh fuzz|vuln\n' >&2
    exit 2
    ;;
esac

if (( ${#failures[@]} > 0 )); then
  printf '\nChecks failed:\n' >&2
  printf '  %s\n' "${failures[@]}" >&2
  exit 1
fi
