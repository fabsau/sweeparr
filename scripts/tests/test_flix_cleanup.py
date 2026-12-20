import importlib.util
from pathlib import Path
import sqlite3
from contextlib import closing
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("cleanup", Path(__file__).parents[1] / "flix-sweeparr-cleanup.py")
cleanup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cleanup)


class CleanupTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        base = Path(temp.name)
        cleanup.LOCAL = base / "local"
        cleanup.STAGE = cleanup.LOCAL / "stage"
        cleanup.MERGED = base / "merged"
        self.rel = Path("series/show/episode.mkv")
        self.local = cleanup.LOCAL / self.rel
        self.visible = cleanup.MERGED / self.rel
        self.local.parent.mkdir(parents=True)
        self.visible.parent.mkdir(parents=True)
        cleanup.STAGE.mkdir(mode=0o700)
        self.local.write_bytes(b"episode")
        self.expected = cleanup.identity(self.local.stat())
        cleanup.DB = (base / "test.db").as_uri()
        with closing(sqlite3.connect(cleanup.DB, uri=True)) as db:
            db.executescript("""
                CREATE TABLE upload_jobs AS SELECT 1 id,'saunaflix' server_id,'upload' kind,
                    'uploaded' status,1 scan_verified,1 analysis_verified,'part' verified_part_key,
                    7 bytes,'/media/series/show/episode.mkv' source_path,'' identity,3 item_key,
                    10 created_at,30 finished_at,
                    '{"mapping":{"analysis_mode":"required","source":"/media/series",
                    "remote":"gdrive_crypt_0","destination":"series"}}' execution_json;
                CREATE TABLE scan_history AS SELECT 'saunaflix' server_id,3 item_key,
                    'complete' status,20 finished_at,'[]' missing_caps_json,'verified' detail;
            """)
            db.execute("UPDATE upload_jobs SET identity=?", (self.expected,))
            db.commit()
            self.row = db.execute(cleanup.QUERY).fetchone()
        self.assertIsNotNone(self.row)

    def test_strict_gates(self):
        with closing(sqlite3.connect(cleanup.DB, uri=True)) as db:
            for change in ("upload_jobs SET status='waiting_scan'", "upload_jobs SET scan_verified=0",
                           "upload_jobs SET analysis_verified=0", "upload_jobs SET verified_part_key=''",
                           "upload_jobs SET execution_json='{}'", "scan_history SET detail='Dry-run'",
                           "scan_history SET missing_caps_json='[1]'", "scan_history SET finished_at=5"):
                db.execute("UPDATE " + change)
                self.assertIsNone(db.execute(cleanup.QUERY).fetchone())
                db.rollback()

    @patch.object(cleanup, "run", return_value='{"result":{"series/show":"OK"}}')
    def test_restore_and_success(self, run):
        for content in (b"badfile", b"episode"):
            self.visible.write_bytes(content)
            if content == b"badfile":
                with self.assertRaises(ValueError):
                    cleanup.release(self.rel, self.expected, 7, 1)
                self.assertEqual(self.local.read_bytes(), b"episode")
            else:
                cleanup.release(self.rel, self.expected, 7, 1)
                self.assertFalse(self.local.exists())
            self.assertEqual(list(cleanup.STAGE.iterdir()), [])

    def test_replacement_is_restored(self):
        self.local.write_bytes(b"new")
        with self.assertRaises(ValueError):
            cleanup.release(self.rel, self.expected, 7, 1)
        self.assertEqual(self.local.read_bytes(), b"new")

    @patch.object(cleanup, "remote_info", return_value=("id", 7, "time"))
    @patch.object(cleanup, "run", return_value="")
    def test_no_explicit_match(self, run, info):
        with patch("sys.argv", ["cleanup", "--apply"]):
            self.assertEqual(cleanup.process(self.row), -1)
        self.assertTrue(self.local.exists())

    @patch.object(cleanup, "remote_info", side_effect=[("id", 7, "time"), ("other", 7, "time")])
    @patch.object(cleanup, "checksum", return_value=True)
    def test_remote_changed(self, check, info):
        with patch.object(cleanup, "database", return_value=cleanup.DB), patch("sys.argv", ["cleanup", "--apply"]):
            self.assertEqual(cleanup.process(self.row), -1)
        self.assertTrue(self.local.exists())

    @patch.object(cleanup, "run", return_value='[{"Name":"episode.mkv"},{"Name":"episode.mkv"}]')
    def test_duplicates(self, run):
        with self.assertRaises(ValueError):
            cleanup.remote_info(self.rel)

    def test_interrupted_claim(self):
        claim = cleanup.STAGE / "verified-1-deadbeef.remove"
        self.local.rename(claim)
        self.local.write_bytes(b"replacement")
        cleanup.restore_interrupted([self.row])
        self.assertEqual(self.local.read_bytes(), b"replacement")
        self.assertTrue(claim.exists())
        self.local.unlink()
        cleanup.restore_interrupted([self.row])
        self.assertEqual(self.local.read_bytes(), b"episode")
        self.assertFalse(claim.exists())

    def test_stale_union_refresh(self):
        refreshes = []
        def rc(*args):
            if "vfs/refresh" in args:
                refreshes.append(args)
                if len(refreshes) == 2:
                    self.visible.write_bytes(b"episode")
                return '{"result":{"series/show":"OK"}}'
            return "{}"

        with patch.object(cleanup, "run", side_effect=rc) as remote:
            cleanup.release(self.rel, self.expected, 7, 1)
            self.assertEqual(remote.call_count, 4)
        self.assertFalse(self.local.exists())
        self.assertTrue(self.visible.exists())
