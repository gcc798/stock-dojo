"""验证未关闭 WAL 的快照读写和防覆盖。"""

import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

from scripts.backup import ROOT, backup


class BackupTest(unittest.TestCase):
    def test_wal(self) -> None:
        work = ROOT / '.agents.work/tasks/backup-test'
        work.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=work) as directory:
            source = Path(directory) / 'live.db'
            target = Path(directory) / 'copy.db'
            with closing(sqlite3.connect(source)) as db:
                db.execute('PRAGMA journal_mode=WAL')
                for table in ('passages', 'search', 'study_history', 'goose_db_version'):
                    db.execute(f'CREATE TABLE {table}(value TEXT)')
                db.execute("INSERT INTO study_history VALUES ('已提交')")
                db.commit()
                db.execute("INSERT INTO study_history VALUES ('未提交')")
                self.assertEqual(backup(source, target)['study_history'], 1)
                with self.assertRaises(FileExistsError):
                    backup(source, target)
            self.assertEqual(target.stat().st_mode & 0o777, 0o600)
            with closing(sqlite3.connect(target)) as restored:
                self.assertEqual(restored.execute('SELECT * FROM study_history').fetchall(), [('已提交',)])
