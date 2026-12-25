#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

RUN_LINT=0
RUN_BACKEND=0
RUN_FRONTEND=0
RUN_FUZZ=0
RUN_E2E=0
RUN_DOCKER=0
RUN_QUICK=0
EXPLICIT=0

for arg in "$@"; do
  case "$arg" in
    --fast)
      EXPLICIT=1
      RUN_LINT=1
      RUN_BACKEND=1
      RUN_FRONTEND=1
      RUN_FUZZ=1
      ;;
    --quick)
      EXPLICIT=1
      RUN_QUICK=1
      ;;
    --lint)
      EXPLICIT=1
      RUN_LINT=1
      ;;
    --backend)
      EXPLICIT=1
      RUN_BACKEND=1
      ;;
    --frontend)
      EXPLICIT=1
      RUN_FRONTEND=1
      ;;
    --fuzz)
      EXPLICIT=1
      RUN_FUZZ=1
      ;;
    --e2e)
      EXPLICIT=1
      RUN_E2E=1
      ;;
    --docker)
      EXPLICIT=1
      RUN_DOCKER=1
      ;;
    -h | --help)
      echo "Usage: $0 [--fast|--quick|--lint|--frontend|--backend|--fuzz|--e2e|--docker]"
      echo "  Default (no flags): runs all verification stages."
      echo "  --fast   runs --lint --backend --frontend --fuzz (skips E2E and Docker)."
      echo "  --quick  fast pre-push check (treefmt, policy_lint, go vet, go test without -race)."
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 2
      ;;
  esac
done

if [[ "$EXPLICIT" -eq 0 ]]; then
  RUN_LINT=1
  RUN_BACKEND=1
  RUN_FRONTEND=1
  RUN_FUZZ=1
  RUN_E2E=1
  RUN_DOCKER=1
fi

if [[ "${SWEEPARR_DEVSHELL:-0}" != "1" && "${CI:-false}" != "true" ]]; then
  exec nix develop --no-warn-dirty --command "$0" "$@"
fi

if [[ "$RUN_QUICK" -eq 1 ]]; then
  echo "==> [quick] Running fast pre-push checks (treefmt, policy_lint, go vet, go test)..."
  treefmt --no-cache --fail-on-change
  python3 linters/policy_lint.py --root "$ROOT"
  go vet ./...
  STRICT_TESTS=1 go test -count=1 ./...
  echo "==> QUICK VERIFICATION PASSED."
  exit 0
fi

if [[ "$RUN_LINT" -eq 1 ]]; then
  echo "==> [lint] Running Tier-1 linters, formatters, OpenAPI & Tier-2 policy checks..."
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
fi

if [[ "$RUN_FRONTEND" -eq 1 ]]; then
  echo "==> [frontend] Running frontend typecheck, Vitest, and production build..."
  npm --prefix web run typecheck
  npm --prefix web test
  npm --prefix web run build
fi

if [[ "$RUN_BACKEND" -eq 1 ]]; then
  echo "==> [backend] Running Go vet, race tests (STRICT_TESTS=1), and Python script tests..."
  go vet ./...
  STRICT_TESTS=1 go test -race -count=1 ./...
  python3 -m unittest discover -s scripts/tests -v
fi

if [[ "$RUN_FUZZ" -eq 1 ]]; then
  echo "==> [fuzz] Running Go fuzz smoke checks (2s each)..."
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
fi

if [[ "$RUN_E2E" -eq 1 ]]; then
  echo "==> [e2e] Running Playwright + axe-core E2E suite (desktop/tablet/mobile)..."
  npm --prefix web run e2e
fi

if [[ "$RUN_DOCKER" -eq 1 ]]; then
  echo "==> [docker] Running Docker build check..."
  if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
    docker build -t sweeparr:verify-local .
  else
    echo "    docker daemon not reachable; skipping local image build."
  fi
fi

echo "==> ALL VERIFICATION CHECKS PASSED."
