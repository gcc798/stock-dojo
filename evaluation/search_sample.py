"""在扩展样本上运行离线全文检索，查看原段或评估开发题覆盖。"""

import argparse
import json
import sqlite3
from pathlib import Path

from run_combo import DATA, ROOT, lexical_index, terms


def search(db: sqlite3.Connection, question: str) -> list[str]:
    """返回前二十个原段，排序规则与组合测试的全文检索一致。"""
    tokens = sorted(set(terms(question)))
    if not tokens:
        return []
    match = ' OR '.join(f'"{word}"' for word in tokens)
    return [key for key, in db.execute(
        'SELECT id FROM passages WHERE passages MATCH ? ORDER BY bm25(passages, 0, 2, 1), id LIMIT 20',
        (match,),
    )]


def with_context(ranked: list[str], rows: dict[str, dict]) -> list[str]:
    """保留前六个结果，再补同来源相邻编号，不跨缺号补正文。"""
    keys = ranked[:6]
    for key in ranked[:6]:
        uid, number = key.split(':')
        for offset in (-1, 1):
            neighbor = f'{uid}:{int(number) + offset}'
            if neighbor in rows and neighbor not in keys:
                keys.append(neighbor)
    return list(dict.fromkeys(keys + ranked))[:20]


def benchmark(db: sqlite3.Connection, rows: dict[str, dict], context: bool) -> None:
    """仅统计已标注原段的覆盖，避免把命中当作回答通过。"""
    questions = json.loads((DATA / 'questions.json').read_text(encoding='utf-8'))
    for item in questions:
        if not item['evidence']:
            continue
        ranked = search(db, item['question'])
        if context:
            ranked = with_context(ranked, rows)
        ranks = [min((ranked.index(k) + 1 for k in group if k in ranked), default=None)
                 for group in item['evidence']]
        print(item['id'], ' '.join(str(rank) if rank else '>20' for rank in ranks))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--query', help='至少两个连续汉字或一个英文、数字词')
    mode.add_argument('--dev', action='store_true', help='显示各必要证据组的首个命中排名')
    parser.add_argument('--context', action='store_true', help='补充同来源的相邻段落')
    parser.add_argument('--data', type=Path, default=ROOT / 'data/corpus-audit/v1')
    args = parser.parse_args()
    with (args.data / 'sample.jsonl').open(encoding='utf-8') as stream:
        rows = {r['id']: r for r in map(json.loads, stream) if r['searchable']}
    db = lexical_index({key: row['title'] + '\n' + row['text'] for key, row in rows.items()})
    try:
        if args.dev:
            benchmark(db, rows, args.context)
            return
        ranked = search(db, args.query)
        if not ranked:
            print('样本未命中，请检查术语或换用两个以上连续汉字。')
        keys = with_context(ranked[:3], rows) if args.context else ranked[:3]
        for key in keys:
            row = rows[key]
            print(f"[{key}] {row['title']}　第 {row['line']} 行　{row['marker']}\n{row['text']}\n")
    finally:
        db.close()


if __name__ == '__main__':
    main()
