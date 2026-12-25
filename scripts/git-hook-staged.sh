#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(git rev-parse --show-toplevel)"
cd "$REPO_ROOT"

STAGE_DIR=""
CACHE_DIR=""

cleanup_temp_dirs() {
  if [[ -n "$STAGE_DIR" ]]; then
    rm -rf "$STAGE_DIR"
  fi
  if [[ -n "$CACHE_DIR" ]]; then
    rm -rf "$CACHE_DIR"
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

if [[ "${SWEEPARR_DEVSHELL:-0}" != "1" ]]; then
  exec nix develop --no-warn-dirty --command "$0" "$@"
fi

run_pre_commit() {
  gitleaks protect --staged --redact --verbose --config .gitleaks.toml

  local -a staged_files=()
  mapfile -d '' staged_files < <(git diff --cached --name-only --diff-filter=ACMR -z)
  if [[ "${#staged_files[@]}" -eq 0 ]]; then
    return 0
  fi

  STAGE_DIR="$(mktemp -d)"
  CACHE_DIR="$(mktemp -d)"
  git checkout-index -a --prefix="$STAGE_DIR/"

  local -a go_files=() web_files=() py_files=() sh_files=() nix_files=()
  local -a yaml_files=() json_files=() toml_files=() md_files=() all_files=()
  local rel

  for rel in "${staged_files[@]}"; do
    [[ -f "$STAGE_DIR/$rel" ]] || continue
    all_files+=("$rel")
    case "$rel" in
      *.go) go_files+=("$rel") ;;
      web/src/generated/* | web/dist/* | web/node_modules/*) ;;
      web/*.ts | web/*.tsx | web/src/* | web/pwa/* | web/e2e/*) web_files+=("$rel") ;;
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

  if [[ "${#all_files[@]}" -eq 0 ]]; then
    return 0
  fi

  pushd "$STAGE_DIR" >/dev/null

  if [[ "${#go_files[@]}" -gt 0 ]]; then
    local unformatted_go
    unformatted_go="$(gofmt -l "${go_files[@]}")"
    if [[ -n "$unformatted_go" ]]; then
      printf 'Unformatted Go files:\n%s\n' "$unformatted_go" >&2
      return 1
    fi
  fi

  if [[ "${#web_files[@]}" -gt 0 && -f web/biome.json ]]; then
    local -a web_rel=()
    for f in "${web_files[@]}"; do
      web_rel+=("${f#web/}")
    done
    (cd web && biome check "${web_rel[@]}")
  fi

  if [[ "${#py_files[@]}" -gt 0 ]]; then
    RUFF_CACHE_DIR="$CACHE_DIR/ruff" ruff check "${py_files[@]}"
    RUFF_CACHE_DIR="$CACHE_DIR/ruff" ruff format --check "${py_files[@]}"
  fi

  if [[ "${#sh_files[@]}" -gt 0 ]]; then
    shellcheck -x "${sh_files[@]}"
    shfmt -d -i 2 -ci -bn "${sh_files[@]}"
  fi

  if [[ "${#nix_files[@]}" -gt 0 ]]; then
    nixfmt --check "${nix_files[@]}"
  fi

  if [[ "${#yaml_files[@]}" -gt 0 ]]; then
    yamllint -c .yamllint.yaml "${yaml_files[@]}"
  fi

  if [[ "${#json_files[@]}" -gt 0 ]]; then
    local jf
    for jf in "${json_files[@]}"; do
      jq empty "$jf"
    done
  fi

  if [[ "${#toml_files[@]}" -gt 0 ]]; then
    taplo check "${toml_files[@]}"
    taplo fmt --check "${toml_files[@]}"
  fi

  if [[ "${#md_files[@]}" -gt 0 ]]; then
    markdownlint-cli2 "${md_files[@]}"
  fi

  if [[ -f _typos.toml ]]; then
    typos --config _typos.toml
  fi
  if [[ -f "$STAGE_DIR/linters/policy_lint.py" ]]; then
    PYTHONPATH="$STAGE_DIR${PYTHONPATH:+:$PYTHONPATH}" python3 "$STAGE_DIR/linters/policy_lint.py" --root "$STAGE_DIR"
  fi

  popd >/dev/null
}

run_pre_push() {
  ./scripts/verify.sh --quick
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
