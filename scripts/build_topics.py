"""校验与维护作者思想总纲（mind.json）及跨课专题知识库（topics.json）。"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_CORPUS = ROOT / 'data/corpus-audit/full-v1/corpus.jsonl'
MIND_PATH = ROOT / 'masters/laiquyouxin/mind.json'
TOPICS_PATH = ROOT / 'masters/laiquyouxin/topics.json'


def load_searchable_passages(corpus_path: Path) -> dict[str, dict[str, object]]:
    """读取全量审计语料中允许检索的原段映射。"""
    passages: dict[str, dict[str, object]] = {}
    with corpus_path.open(encoding='utf-8') as stream:
        for line in stream:
            row = json.loads(line)
            if row.get('searchable'):
                passages[str(row['id'])] = row
    return passages


def verify_knowledge(corpus_path: Path, mind_path: Path, topics_path: Path) -> list[str]:
    """核对思想总纲与跨课专题字段完整性及所有原段 ID 是否可定位。"""
    errors: list[str] = []
    if not mind_path.is_file():
        return [f'缺少思想总纲文件: {mind_path}']
    if not topics_path.is_file():
        return [f'缺少跨课专题文件: {topics_path}']
    if not corpus_path.is_file():
        return [f'缺少全量语料文件: {corpus_path}']

    mind = json.loads(mind_path.read_text(encoding='utf-8'))
    if not isinstance(mind.get('identity'), dict) or not mind['identity'].get('name'):
        errors.append('mind.json 缺少有效的 identity.name')
    for field in ('voice', 'framework', 'market_discussion_rules', 'guardrails'):
        if not isinstance(mind.get(field), list) or not mind[field]:
            errors.append(f'mind.json 缺少非空列表字段: {field}')

    passages = load_searchable_passages(corpus_path)
    topics_data = json.loads(topics_path.read_text(encoding='utf-8'))
    topics = topics_data.get('topics')
    if not isinstance(topics, list) or not topics:
        errors.append('topics.json 缺少非空 topics 列表')
        return errors

    seen_ids: set[str] = set()
    for topic in topics:
        tid = str(topic.get('id', '')).strip()
        if not tid:
            errors.append('存在缺少 id 的专题')
            continue
        if tid in seen_ids:
            errors.append(f'专题 id 重复: {tid}')
        seen_ids.add(tid)
        for field in ('name', 'category', 'summary'):
            if not str(topic.get(field, '')).strip():
                errors.append(f'专题 {tid} 缺少字段: {field}')
        for field in ('keywords', 'rules', 'passages'):
            if not isinstance(topic.get(field), list) or not topic[field]:
                errors.append(f'专题 {tid} 缺少非空列表: {field}')
        for pid in topic.get('passages', []):
            if str(pid) not in passages:
                errors.append(f'专题 {tid} 引用了不可检索或不存在的原段: {pid}')
    return errors


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--corpus', type=Path, default=DEFAULT_CORPUS, help='全量语料 corpus.jsonl 路径')
    parser.add_argument('--mind', type=Path, default=MIND_PATH, help='思想总纲 JSON 路径')
    parser.add_argument('--topics', type=Path, default=TOPICS_PATH, help='跨课专题 JSON 路径')
    args = parser.parse_args()

    errors = verify_knowledge(args.corpus, args.mind, args.topics)
    if errors:
        for item in errors:
            print(f'[错误] {item}', file=sys.stderr)
        raise SystemExit(1)

    topics = json.loads(args.topics.read_text(encoding='utf-8'))['topics']
    total_refs = sum(len(t['passages']) for t in topics)
    unique_courses = {pid.split(':')[0] for t in topics for pid in t['passages']}
    print(f'校验通过：{len(topics)} 个跨课专题，覆盖 {len(unique_courses)} 门核心课程、{total_refs} 个已验证原段。')


if __name__ == '__main__':
    main()
