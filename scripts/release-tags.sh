#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
version=${1:-}
if [[ ! "$version" =~ ^v[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf 'Expected a stable Go release version for this module path, got %q\n' "$version" >&2
  exit 2
fi

commit=$(git rev-parse --verify HEAD)
refs=("refs/tags/$version")
for manifest in integrations/*/go.mod; do
  [[ -f "$manifest" ]] || continue
  refs+=("refs/tags/${manifest%/go.mod}/$version")
done

remote=$(git ls-remote --tags origin)
pending=()
for ref in "${refs[@]}"; do
  existing=$(awk -v ref="$ref" '$2 == ref {oid=$1} $2 == ref "^{}" {peeled=$1} END {print peeled ? peeled : oid}' <<< "$remote")
  if [[ -z "$existing" ]]; then
    pending+=("$commit:$ref")
  elif [[ "$existing" != "$commit" ]]; then
    printf 'Remote %s already points to %s, expected %s\n' "$ref" "$existing" "$commit" >&2
    exit 1
  fi
done

if (( ${#pending[@]} > 0 )); then
  git push --atomic origin "${pending[@]}"
fi
printf 'Verified %s release tags at %s\n' "${#refs[@]}" "$commit"
