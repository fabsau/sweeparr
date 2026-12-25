#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

FAST=0
for arg in "$@"; do
  case "$arg" in
    --fast) FAST=1 ;;
    -h | --help)
      echo "Usage: $0 [--fast]"
      echo "  Runs linters, policy checks, unit/race tests, fuzz smoke, E2E, and Docker checks."
      echo "  --fast skips Playwright E2E and Docker build checks."
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

if [[ "${SWEEPARR_DEVSHELL:-0}" != "1" ]]; then
  exec nix develop --no-warn-dirty --command "$0" "$@"
fi

echo "==> [1/6] Running Tier-1 linters, formatters, OpenAPI & Tier-2 policy checks..."
treefmt --no-cache --fail-on-change
golangci-lint run ./...
(cd web && biome check .)
if [[ -f web/package.json && -d web/node_modules ]]; then
  npm --prefix web run knip
fi
find scripts .githooks -type f \( -name '*.sh' -o -path '.githooks/*' \) -print0 | xargs -0 shellcheck -x
ruff check linters scripts
ruff format --check linters scripts
yamllint -c .yamllint.yaml .
markdownlint-cli2 "**/*.md"
typos --config _typos.toml
gitleaks detect --no-git --source . --config .gitleaks.toml --redact
if [[ -d scripts/openapi/node_modules ]]; then
  npm --prefix scripts/openapi run check
fi
python3 linters/policy_lint.py --root "$ROOT"
python3 -m unittest discover -s linters/tests -v

echo "==> [2/6] Running Go tests (race + STRICT_TESTS=1) and Python script tests..."
STRICT_TESTS=1 go test -race -count=1 ./...
python3 -m unittest discover -s scripts/tests -v

echo "==> [3/6] Running frontend typecheck, Vitest, and production build..."
npm --prefix web run typecheck
npm --prefix web test
npm --prefix web run build

echo "==> [4/6] Running Go fuzz smoke checks (2s each)..."
fuzz_ran=0
while IFS=: read -r pkg fuzz_fn; do
  [[ -z "$pkg" || -z "$fuzz_fn" ]] && continue
  echo "    fuzz: $pkg $fuzz_fn"
  go test -run='^$' -fuzz="^${fuzz_fn}$" -fuzztime=2s "$pkg"
  fuzz_ran=$((fuzz_ran + 1))
done < <(
  find internal cmd -name '*_test.go' -print0 \
    | xargs -0 grep -H -E '^func Fuzz[A-Za-z0-9_]+\(' \
    | sed -E 's|^(.+)/[^/]+:func (Fuzz[A-Za-z0-9_]+)\(.*|./\1:\2|' \
    | sort -u
)
echo "    fuzz targets executed: $fuzz_ran"

if [[ "$FAST" -eq 0 ]]; then
  echo "==> [5/6] Running Playwright + axe-core E2E suite (desktop/tablet/mobile)..."
  npm --prefix web run e2e

  echo "==> [6/6] Running Docker build check..."
  if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
    docker build -t sweeparr:verify-local .
  else
    echo "    docker daemon not reachable; skipping local image build."
  fi
else
  echo "==> [5/6] Skipped Playwright E2E (--fast)."
  echo "==> [6/6] Skipped Docker build check (--fast)."
fi

echo "==> ALL VERIFICATION CHECKS PASSED."
