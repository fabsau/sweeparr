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
RUN_SECURITY=0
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
    --security)
      EXPLICIT=1
      RUN_SECURITY=1
      ;;
    -h | --help)
      echo "Usage: $0 [--fast|--quick|--lint|--frontend|--backend|--fuzz|--e2e|--docker|--security]"
      echo "  Default:    runs --lint --frontend --backend --fuzz --e2e --docker in parallel phases."
      echo "  --fast      runs --lint --frontend --backend --fuzz (skips E2E, Docker, and online security)."
      echo "  --quick     ultra-fast check (treefmt, policy_lint, go vet, go test without -race)."
      echo "  --security  runs online/deep security checks (govulncheck, npm audit, gitleaks git history)."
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

if [[ "${SWEEPARR_DEVSHELL:-0}" != "1" && "${CI:-false}" != "true" ]] && command -v nix >/dev/null 2>&1; then
  exec nix develop --no-warn-dirty --command "$0" "$@"
fi

# shellcheck source=scripts/lib/parallel.sh
source "$ROOT/scripts/lib/parallel.sh"
trap parallel_cleanup EXIT

CACHE_ROOT="${XDG_CACHE_HOME:-$HOME/.cache}/sweeparr-ci"
mkdir -p "$CACHE_ROOT"
export GOLANGCI_LINT_CACHE="${GOLANGCI_LINT_CACHE:-$CACHE_ROOT/golangci-lint}"
export RUFF_CACHE_DIR="${RUFF_CACHE_DIR:-$CACHE_ROOT/ruff}"
export MYPY_CACHE_DIR="${MYPY_CACHE_DIR:-$CACHE_ROOT/mypy}"

run_shellcheck_all() {
  find scripts .githooks -type f \( -name '*.sh' -o -path '.githooks/*' \) -print0 | xargs -0 shellcheck -x
}

run_frontend_pipeline() {
  parallel_init
  parallel_run "web: tsc --noEmit" npm --prefix web run typecheck
  parallel_run "web: vitest" npm --prefix web test
  parallel_wait
  npm --prefix web run build:vite
}

run_docker_check() {
  if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
    docker build -t sweeparr:verify-local .
  else
    echo "docker daemon not reachable; skipping local image build."
  fi
}

if [[ "$RUN_QUICK" -eq 1 ]]; then
  echo "==> [quick] Running parallel quick checks..."
  parallel_init
  parallel_run "treefmt" treefmt --fail-on-change
  parallel_run "policy_lint" python3 linters/policy_lint.py --root "$ROOT"
  parallel_run "go vet" go vet ./...
  parallel_run "go test (strict)" env STRICT_TESTS=1 go test -count=1 ./...
  parallel_wait
  echo "==> QUICK VERIFICATION PASSED."
  exit 0
fi

# Phase 1: Frontend build + all non-Go linters in parallel
if [[ "$RUN_LINT" -eq 1 || "$RUN_FRONTEND" -eq 1 ]]; then
  echo "==> [phase 1] Running frontend & static/policy linters in parallel..."
  parallel_init

  if [[ "$RUN_FRONTEND" -eq 1 ]]; then
    parallel_run "frontend (tsc+vitest+vite)" run_frontend_pipeline
  fi

  if [[ "$RUN_LINT" -eq 1 ]]; then
    parallel_run "treefmt" treefmt --fail-on-change
    parallel_run "biome" bash -c 'cd web && biome check --error-on-warnings --diagnostic-level=info .'
    if [[ -f web/package.json && -d web/node_modules ]]; then
      parallel_run "knip" npm --prefix web run knip
    fi
    parallel_run "shellcheck" run_shellcheck_all
    parallel_run "ruff check" ruff check linters scripts
    parallel_run "ruff format" ruff format --check linters scripts
    parallel_run "mypy" mypy linters scripts
    parallel_run "yamllint" yamllint --strict -c .yamllint.yaml .
    parallel_run "markdownlint" markdownlint-cli2 "**/*.md"
    parallel_run "typos" typos --config _typos.toml
    parallel_run "gitleaks (working tree)" gitleaks detect --no-git --source . --config .gitleaks.toml --redact
    parallel_run "policy_lint" python3 linters/policy_lint.py --root "$ROOT"
    parallel_run "linters/tests" python3 -m unittest discover -s linters/tests -v
  fi

  parallel_wait
fi

# Phase 2: Go lint, OpenAPI contract, backend race+shuffle tests, and script tests in parallel
if [[ "$RUN_LINT" -eq 1 || "$RUN_BACKEND" -eq 1 ]]; then
  echo "==> [phase 2] Running Go lint, backend tests & OpenAPI checks in parallel..."
  parallel_init

  if [[ "$RUN_LINT" -eq 1 ]]; then
    parallel_run "golangci-lint" golangci-lint run ./...
    if [[ -d scripts/openapi/node_modules ]]; then
      parallel_run "openapi drift check" npm --prefix scripts/openapi run check
    fi
  fi

  if [[ "$RUN_BACKEND" -eq 1 ]]; then
    parallel_run "go vet" go vet ./...
    parallel_run "go test -race -shuffle=on" env STRICT_TESTS=1 go test -race -shuffle=on -count=1 ./...
    parallel_run "scripts/tests" python3 -m unittest discover -s scripts/tests -v
  fi

  parallel_wait
fi

# Phase 2b: Fuzz smoke checks run after race tests (with -parallel=1) so CPU-bound fuzzers
# never starve latency-sensitive tests on smaller CI runners.
if [[ "$RUN_FUZZ" -eq 1 ]]; then
  echo "==> [fuzz] Running Go fuzz smoke checks in parallel (2s each, -parallel=1)..."
  parallel_init
  while IFS=: read -r pkg fuzz_fn; do
    [[ -z "$pkg" || -z "$fuzz_fn" ]] && continue
    parallel_run "fuzz: $fuzz_fn" go test -run='^$' -fuzz="^${fuzz_fn}$" -fuzztime=2s -parallel=1 "$pkg"
  done < <(
    find internal cmd -name '*_test.go' -print0 \
      | xargs -0 grep -H -E '^func Fuzz[A-Za-z0-9_]+\(' \
      | sed -E 's|^(.+)/[^/]+:func (Fuzz[A-Za-z0-9_]+)\(.*|./\1:\2|' \
      | sort -u
  )
  parallel_wait
fi

# Phase 3: E2E, Docker, and optional online Security audit in parallel
if [[ "$RUN_E2E" -eq 1 || "$RUN_DOCKER" -eq 1 || "$RUN_SECURITY" -eq 1 ]]; then
  echo "==> [phase 3] Running E2E / Docker / Security checks..."
  parallel_init

  if [[ "$RUN_E2E" -eq 1 ]]; then
    parallel_run "playwright e2e + axe" npm --prefix web run e2e
  fi

  if [[ "$RUN_DOCKER" -eq 1 ]]; then
    parallel_run "docker build" run_docker_check
  fi

  if [[ "$RUN_SECURITY" -eq 1 ]]; then
    parallel_run "govulncheck" go tool -modfile=tools/go.mod govulncheck ./...
    parallel_run "npm audit (web)" npm --prefix web audit --audit-level=high
    parallel_run "npm audit (openapi)" npm --prefix scripts/openapi audit --audit-level=high
    parallel_run "gitleaks (git history)" gitleaks git --config .gitleaks.toml --redact --no-banner
  fi

  parallel_wait
fi

echo "==> ALL VERIFICATION CHECKS PASSED."
