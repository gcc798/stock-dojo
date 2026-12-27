"""使用 SQLite 在线备份接口复制知识库，检查完整性，拒绝覆盖已有文件。"""

import argparse
import os
import sqlite3
from contextlib import closing
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def backup(source: Path, target: Path) -> dict[str, int]:
    """只读打开源库，成功时生成权限为 0600 的独立副本。"""
    if not source.is_file():
        raise FileNotFoundError(source)
    target.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.close(os.open(target, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
    try:
        with closing(sqlite3.connect(source.resolve().as_uri() + '?mode=ro', uri=True)) as src:
            with closing(sqlite3.connect(target)) as dst:
                src.backup(dst, pages=256)
                dst.execute('PRAGMA journal_mode=DELETE')
                if dst.execute('PRAGMA integrity_check').fetchall() != [('ok',)]:
                    raise ValueError('副本完整性校验失败')
                return {table: dst.execute(f'SELECT count(*) FROM {table}').fetchone()[0]
                        for table in ('passages', 'search', 'study_history', 'goose_db_version')}
    except (sqlite3.Error, OSError, ValueError):
        target.unlink(missing_ok=True)
        raise


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('name', help='新副本名称，不含路径')
    args = parser.parse_args()
    if not args.name or Path(args.name).name != args.name:
        parser.error('请填写单个文件名')
    result = backup(ROOT / 'data/knowledge.sqlite3', ROOT / 'data/backups' / (args.name + '.sqlite3'))
    print(result)


if __name__ == '__main__':
    main()
