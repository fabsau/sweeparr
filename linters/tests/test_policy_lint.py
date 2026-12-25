"""Unit tests for Sweeparr Tier-2 policy linter and git hooks."""

from __future__ import annotations

from pathlib import Path
import subprocess
import tempfile
import unittest

from linters.policy_lint import run_policy_lint

REPO_ROOT = Path(__file__).resolve().parents[2]


class PolicyLintTests(unittest.TestCase):
    def _write(self, root: Path, rel: str, content: str, executable: bool = False) -> Path:
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")
        if executable:
            path.chmod(0o755)
        return path

    def test_locale_key_and_placeholder_parity(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(
                root,
                "web/src/locales/en.ts",
                'export default {\n  "hello": "Hello {{name}}",\n  "bye": "Bye",\n};\n',
            )
            self._write(
                root,
                "web/src/locales/de.ts",
                'export default {\n  "hello": "Hallo {{user}}",\n};\n',
            )
            rules = {f.rule for f in run_policy_lint(root)}
            self.assertIn("locale-key-parity", rules)
            self.assertIn("locale-placeholder-parity", rules)

    def test_sql_outside_db_and_waiver(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "internal/api/bad.go", 'package api\nimport (\n\t"database/sql"\n)\n')
            self._write(
                root,
                "internal/api/waived.go",
                'package api\nimport (\n\t// lint-allow: no-sql-outside-db (Legacy test seam.)\n\t"database/sql"\n)\n',
            )
            findings = [f for f in run_policy_lint(root) if f.rule == "no-sql-outside-db"]
            self.assertEqual([f.path for f in findings], ["internal/api/bad.go"])

    def test_unwaived_skip_rejected_unless_strict_guarded(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "internal/pkg/bad_test.go", 'package pkg\nfunc TestX(t *testing.T) { t.Skip("nope") }\n')
            self._write(
                root,
                "internal/pkg/good_test.go",
                'package pkg\nfunc TestY(t *testing.T) {\n\tif os.Getenv("STRICT_TESTS") == "1" { t.Fatal("missing") }\n\tt.Skip("opt")\n}\n',
            )
            findings = [f for f in run_policy_lint(root) if f.rule == "no-unwaived-skip"]
            self.assertEqual([f.path for f in findings], ["internal/pkg/bad_test.go"])

    def test_scratch_docs_and_private_ops_leak(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "docs/debug-prompt.md", "notes\n")
            self._write(root, "scripts/helper.sh", "#!/usr/bin/env bash\nset -euo pipefail\necho scan.sauna.re\n", True)
            rules = {f.rule for f in run_policy_lint(root)}
            self.assertIn("no-scratch-docs", rules)
            self.assertIn("no-private-ops-leak", rules)

    def test_shell_strict_mode_and_eval(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write(root, "scripts/unsafe.sh", '#!/usr/bin/env bash\neval "$CMD"\n', True)
            rules = {f.rule for f in run_policy_lint(root)}
            self.assertIn("shell-strict-mode", rules)
            self.assertIn("no-shell-eval", rules)

    def test_commit_msg_hook_enforces_conventional_commits(self) -> None:
        hook = REPO_ROOT / ".githooks" / "commit-msg"
        with tempfile.TemporaryDirectory() as tmp:
            msg_file = Path(tmp) / "MSG"
            msg_file.write_text("bad commit message\n", encoding="utf-8")
            bad = subprocess.run([str(hook), str(msg_file)], capture_output=True, text=True)
            self.assertNotEqual(bad.returncode, 0)

            msg_file.write_text("fix(engine): re-check dry run before delete\n", encoding="utf-8")
            good = subprocess.run([str(hook), str(msg_file)], capture_output=True, text=True)
            self.assertEqual(good.returncode, 0)


if __name__ == "__main__":
    unittest.main()
