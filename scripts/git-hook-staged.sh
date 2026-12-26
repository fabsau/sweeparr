#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT"

# shellcheck source=scripts/lib/parallel.sh
source "$REPO_ROOT/scripts/lib/parallel.sh"

STAGE_DIR=""
CACHE_ROOT="${XDG_CACHE_HOME:-$HOME/.cache}/sweeparr-ci"

cleanup_temp_dirs() {
  parallel_cleanup
  if [[ -n "$STAGE_DIR" && -d "$STAGE_DIR" ]]; then
    rm -rf "$STAGE_DIR"
  fi
}
trap cleanup_temp_dirs EXIT

run_commit_msg() {
  local msg_file="${1:?commit message file path required}"
  local first_line="" line
  while IFS= read -r line; do
    [[ -z "$line" || "$line" == \#* ]] && continue
    first_line="$line"
    break
  done <"$msg_file"

  if [[ -z "$first_line" ]]; then
    echo "commit-msg: commit message must not be empty." >&2
    return 1
  fi

  if [[ "$first_line" =~ ^(Merge\ |Revert\ \") ]]; then
    return 0
  fi

  local pattern='^(feat|fix|chore|docs|refactor|test|ci|build|perf|style|revert)(\([a-z0-9._/-]+\))?!?: .+'
  if [[ ! "$first_line" =~ $pattern ]]; then
    echo "commit-msg: first line must follow Conventional Commits (e.g. 'fix(engine): guard dry-run'):" >&2
    echo "  got: $first_line" >&2
    return 1
  fi
}

if [[ "${1:-}" == "commit-msg" ]]; then
  run_commit_msg "${2:-}"
  exit 0
fi

if [[ "${SWEEPARR_DEVSHELL:-0}" != "1" ]] && command -v nix >/dev/null 2>&1; then
  exec nix develop --no-warn-dirty --command "$0" "$@"
fi

check_gofmt() {
  local unformatted
  unformatted="$(gofmt -l "$@")"
  if [[ -n "$unformatted" ]]; then
    printf 'Unformatted Go files:\n%s\n' "$unformatted" >&2
    return 1
  fi
}

check_golangci_pkgs() {
  local -A seen=()
  local -a pkgs=()
  local f dir
  for f in "$@"; do
    dir="./$(dirname "$f")"
    if [[ -z "${seen[$dir]:-}" ]]; then
      seen["$dir"]=1
      pkgs+=("$dir")
    fi
  done
  GOLANGCI_LINT_CACHE="$CACHE_ROOT/golangci-lint" golangci-lint run "${pkgs[@]}"
}

check_jq_files() {
  local jf
  for jf in "$@"; do
    jq empty "$jf"
  done
}

check_python_files() {
  RUFF_CACHE_DIR="$CACHE_ROOT/ruff" ruff check "$@"
  RUFF_CACHE_DIR="$CACHE_ROOT/ruff" ruff format --check "$@"
  MYPY_CACHE_DIR="$CACHE_ROOT/mypy" mypy --config-file pyproject.toml "$@"
}

check_shell_files() {
  shellcheck -x "$@"
  shfmt -d -i 2 -ci -bn "$@"
}

check_toml_files() {
  taplo check "$@"
  taplo fmt --check "$@"
}

run_pre_commit() {
  mkdir -p "$CACHE_ROOT"

  local -a staged_files=()
  mapfile -d '' staged_files < <(git diff --cached --name-only --diff-filter=ACMR -z)
  if [[ "${#staged_files[@]}" -eq 0 ]]; then
    return 0
  fi

  STAGE_DIR="$(mktemp -d)"
  git checkout-index -a --prefix="$STAGE_DIR/"
  if [[ -d "$REPO_ROOT/web/node_modules" ]]; then
    ln -s "$REPO_ROOT/web/node_modules" "$STAGE_DIR/web/node_modules"
  fi
  if [[ -d "$REPO_ROOT/web/dist" ]]; then
    ln -s "$REPO_ROOT/web/dist" "$STAGE_DIR/web/dist"
  else
    mkdir -p "$STAGE_DIR/web/dist"
    printf '<!doctype html><title>stub</title>\n' >"$STAGE_DIR/web/dist/index.html"
  fi

  local -a go_files=() web_files=() ts_files=() py_files=() sh_files=() nix_files=()
  local -a yaml_files=() json_files=() toml_files=() md_files=()
  local rel

  for rel in "${staged_files[@]}"; do
    [[ -f "$STAGE_DIR/$rel" ]] || continue
    case "$rel" in
      *.go) go_files+=("$rel") ;;
      web/src/generated/* | web/dist/* | web/node_modules/*) ;;
      web/*.ts | web/*.tsx)
        web_files+=("$rel")
        ts_files+=("$rel")
        ;;
      web/src/* | web/pwa/* | web/e2e/*) web_files+=("$rel") ;;
      *.py) py_files+=("$rel") ;;
      *.sh | .githooks/*) sh_files+=("$rel") ;;
      *.nix) nix_files+=("$rel") ;;
      *.yaml | *.yml) yaml_files+=("$rel") ;;
      *.json) json_files+=("$rel") ;;
      *.toml) toml_files+=("$rel") ;;
      *.md) md_files+=("$rel") ;;
      *) ;;
    esac
  done

  echo "==> [pre-commit] Running parallel staged checks..."
  parallel_init

  parallel_run "gitleaks (staged)" \
    gitleaks protect --staged --redact --config .gitleaks.toml

  pushd "$STAGE_DIR" >/dev/null

  if [[ "${#go_files[@]}" -gt 0 ]]; then
    parallel_run "gofmt" check_gofmt "${go_files[@]}"
    parallel_run "golangci-lint (staged pkgs)" check_golangci_pkgs "${go_files[@]}"
  fi

  if [[ "${#web_files[@]}" -gt 0 && -f web/biome.json ]]; then
    local -a web_rel=()
    local f
    for f in "${web_files[@]}"; do
      web_rel+=("${f#web/}")
    done
    parallel_run "biome" bash -c 'cd web && biome check --error-on-warnings --diagnostic-level=info "$@"' _ "${web_rel[@]}"
  fi

  if [[ "${#ts_files[@]}" -gt 0 && -d web/node_modules ]]; then
    parallel_run "tsc --noEmit" npm --prefix web run typecheck
  fi

  if [[ "${#py_files[@]}" -gt 0 ]]; then
    parallel_run "ruff + mypy" check_python_files "${py_files[@]}"
  fi

  if [[ "${#sh_files[@]}" -gt 0 ]]; then
    parallel_run "shellcheck + shfmt" check_shell_files "${sh_files[@]}"
  fi

  if [[ "${#nix_files[@]}" -gt 0 ]]; then
    parallel_run "nixfmt" nixfmt --check "${nix_files[@]}"
  fi

  if [[ "${#yaml_files[@]}" -gt 0 ]]; then
    parallel_run "yamllint" yamllint --strict -c .yamllint.yaml "${yaml_files[@]}"
  fi

  if [[ "${#json_files[@]}" -gt 0 ]]; then
    parallel_run "jq" check_jq_files "${json_files[@]}"
  fi

  if [[ "${#toml_files[@]}" -gt 0 ]]; then
    parallel_run "taplo" check_toml_files "${toml_files[@]}"
  fi

  if [[ "${#md_files[@]}" -gt 0 ]]; then
    parallel_run "markdownlint" markdownlint-cli2 "${md_files[@]}"
  fi

  if [[ -f _typos.toml ]]; then
    parallel_run "typos" typos --config _typos.toml
  fi

  if [[ -f "$STAGE_DIR/linters/policy_lint.py" ]]; then
    parallel_run "policy_lint" env PYTHONPATH="$STAGE_DIR${PYTHONPATH:+:$PYTHONPATH}" \
      python3 "$STAGE_DIR/linters/policy_lint.py" --root "$STAGE_DIR"
  fi

  popd >/dev/null
  parallel_wait
}

run_pre_push() {
  ./scripts/verify.sh --fast
}

case "${1:-}" in
  pre-commit) run_pre_commit ;;
  commit-msg) run_commit_msg "${2:-}" ;;
  pre-push) run_pre_push ;;
  *)
    echo "Usage: $0 <pre-commit|commit-msg <file>|pre-push>" >&2
    exit 2
    ;;
esac
