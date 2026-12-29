"""从本地样本浏览教学卡，并在展示前核验来源及逐字引文。"""

import argparse
import json
from pathlib import Path

if __package__:
    from .audit_corpus import ROOT, SOURCE, parse
else:
    from audit_corpus import ROOT, SOURCE, parse


def verify(directory: Path, cards: list[dict], source: Path = SOURCE) -> dict[str, dict]:
    """复核教学卡引用的课程版本、原段内容和定位。"""
    sources = {d['id']: d for d in json.loads((directory / 'sources.json').read_text(encoding='utf-8'))}
    full = directory / 'corpus.jsonl'
    with (full if full.is_file() else directory / 'sample.jsonl').open(encoding='utf-8') as stream:
        rows = {r['id']: r for r in map(json.loads, stream)}
    checked = {}
    for card in cards:
        for point in card['points']:
            for ref in point['evidence']:
                key = ref['passage_id']
                uid = key.split(':', 1)[0]
                doc = sources[uid]
                row = rows[key]
                if uid not in checked:
                    current, originals, _ = parse(source / doc['path'], source)
                    if current['sha256'] != doc['sha256']:
                        raise ValueError(f'{uid} 来源发生变化，请重新审计')
                    checked[uid] = {original['id']: original for original in originals}
                original = checked[uid][key]
                quote = ref['quote']
                if (not row['searchable'] or ref['source_revision'] != doc['sha256']
                        or row['source_sha256'] != doc['sha256'] or not quote or quote not in row['text']
                        or any(row[field] != value for field, value in original.items())):
                    raise ValueError(f'{key} 证据校验失败')
                row['path'] = doc['path']
    return rows


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('keyword', nargs='?', default='', help='卡片名称、模块或知识点中的关键词')
    parser.add_argument('--data', type=Path, default=ROOT / 'data/corpus-audit/v1')
    parser.add_argument('--source', action='store_true', help='展开原段')
    args = parser.parse_args()
    catalog = json.loads((ROOT / 'knowledge/cards.json').read_text(encoding='utf-8'))
    cards = [c for c in catalog['cards'] if args.keyword in json.dumps(c, ensure_ascii=False)]
    if not cards:
        parser.error('样本目录中没有对应条目')
    rows = verify(args.data, cards)
    print(catalog['status'])
    for card in cards:
        print(f"\n{card['module']} / {card['name']}　先了解{'、'.join(card['prerequisites'])}")
        for point in card['points']:
            keys = [ref['passage_id'] for ref in point['evidence']]
            print(f"  {point['label']}　{point['text']} [{', '.join(keys)}]")
            if args.source:
                for key in keys:
                    row = rows[key]
                    print(f"  {row['path']} 第 {row['line']} 行\n  {row['text']}")
        print('  本卡未确定　' + '、'.join(card['unknown']))
        print('  练习　' + card['exercise'])


if __name__ == '__main__':
    main()
