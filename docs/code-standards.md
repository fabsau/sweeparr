# Sweeparr Code Standards & Enforcement

All Go, TypeScript/React, Shell, Python, YAML, and documentation changes in Sweeparr are validated against a three-tier quality, security, and maintainability baseline.

## 1. Tier 1: Industry Linters & Formatters

Configured via [`treefmt.toml`](../treefmt.toml), [`.golangci.yml`](../.golangci.yml), [`web/biome.json`](../web/biome.json), [`web/knip.json`](../web/knip.json), [`pyproject.toml`](../pyproject.toml), [`.shellcheckrc`](../.shellcheckrc), [`.yamllint.yaml`](../.yamllint.yaml), [`.gitleaks.toml`](../.gitleaks.toml), [`.markdownlint-cli2.yaml`](../.markdownlint-cli2.yaml), and [`_typos.toml`](../_typos.toml).

| Domain | Formatter | Static Analysis / Security |
| --- | --- | --- |
| Go | `gofmt` | `golangci-lint` v2 (`errcheck`, `govet`, `staticcheck`, `gosec`, `ineffassign`, `unused`, `bodyclose`, `sqlclosecheck`, `nilerr`, `errorlint`, `noctx`, `contextcheck`) |
| Web (TS/TSX/CSS) | `biome format` | `biome check` (recommended + a11y + unused imports/vars + hook deps), `tsc --noEmit` (strict + unused checks), `knip` (dead files/exports/deps) |
| Python | `ruff format` | `ruff` (McCabe `C901 <= 12`, `PLR`, `S`), `mypy` |
| Shell | `shfmt -i 2 -ci -bn` | `shellcheck -x` |
| Config & Docs | `taplo fmt` | `yamllint`, `jq`, `taplo check`, `markdownlint-cli2`, `typos` |
| Secrets | — | `gitleaks detect --no-git` / `gitleaks protect --staged` |
| API Contract | `cmd/openapi` | `scripts/openapi run check` (`openapi-typescript` drift check) |

## 2. Tier 2: Custom Policy Linter (`linters/policy_lint.py`)

[`linters/policy_lint.py`](../linters/policy_lint.py) enforces repository-specific architecture, modularity, localization, and safety invariants:

- **Modularity budgets** ([`linters/rules/modularity.py`](../linters/rules/modularity.py)):
  - Max file line ceilings: non-test `.go <= 400`, non-test `.ts/.tsx <= 400` (excluding locales and generated code), `.sh <= 250`, `.py <= 300`, `.nix <= 350`.
  - Max function length: non-test Go functions `<= 80` lines, Python functions `<= 60` lines.
  - Cross-file duplicate-block detection (14-line window, >= 420 chars) and orphaned empty-directory checks (`no-empty-dirs`).
- **Locale parity & interpolation** ([`linters/rules/locales.py`](../linters/rules/locales.py)):
  - 100% key parity across all 5 languages (`en`, `de`, `es`, `fr`, `it`) plus matching `{{placeholder}}` sets for every key.
- **Architectural & ops guardrails** ([`linters/rules/architecture.py`](../linters/rules/architecture.py)):
  - `no-sql-outside-db`: forbids importing `database/sql` outside `internal/db/`.
  - `no-private-ops-leak`: forbids personal/homelab operational filenames or hostnames in tracked files.
  - `no-scratch-docs`: forbids scratch prompts, `.go.txt` dumps, and ad-hoc verification reports in `docs/`.
  - `no-unwaived-skip`: forbids unguarded `t.Skip(...)` calls in `*_test.go` without `STRICT_TESTS` gating or waiver.
  - `shell-strict-mode`: requires `set -euo pipefail` (or `set -eu`) in executable `.sh` files and forbids `eval`.

All policy rules are unit-tested by `linters/tests/test_policy_lint.py`.

### Inline Waivers (`# lint-allow` / `// lint-allow`)

Suppressions require an explicit justification in parentheses on the same line or the line immediately above:

```go
// lint-allow: no-unwaived-skip (External fixture optional only when explicitly disabled.)
```

## 3. Tier 3: Testing Pyramid

1. **Unit, Race & Goroutine Leak Tests:** `STRICT_TESTS=1 go test -race -count=1 ./...` with `go.uber.org/goleak` in `internal/engine` and `internal/api`.
2. **Real Integration & Contention Tests:** Real loopback `rclone` RC contract tests (never silently skipped when `STRICT_TESTS=1`), multi-goroutine SQLite WAL contention tests (`internal/db/contention_test.go`), and domain invariant suites in `internal/engine/`.
3. **Go Native Fuzzing:** Fuzz targets for Plex XML/JSON parsing, MP4 chapter box parsing, and MPG progress decoding run in smoke mode (`-fuzztime=2s`) during verification.
4. **Frontend Unit & Component Tests:** `npm --prefix web test` (Vitest + Testing Library).
5. **Playwright + axe-core E2E Suite:** `npm --prefix web run e2e` drives the built `sweeparr --demo` binary across desktop (`1440x900`), tablet (`768x1024`), and mobile (`390x844`) viewports, asserting zero console/page errors, zero horizontal overflow, and zero critical accessibility violations.

## 4. Developer Commands

```bash
# Enter reproducible devShell (auto-enables .githooks and provides rclone + Chromium)
nix develop

# Format all supported languages via treefmt
nix fmt

# Run fast local verification (linters, policy checks, race+strict Go tests, web checks, fuzz smoke)
./scripts/verify.sh --fast

# Run full verification including Playwright E2E and Docker build check
./scripts/verify.sh
```
