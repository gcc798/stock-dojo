"""只读审计课程，生成可追溯清单、重复候选与样本原段。"""

import argparse
import hashlib
import json
import re
import zlib
from collections import Counter, defaultdict
from itertools import combinations
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / '素材/逐课语料'
MARK = re.compile(r'^〔原段 (\d+) · 原标 [^\n〕]+〕$', re.M)
TERMS = '竞价 三一 三日选股 低吸 龙头 题材 情绪 仓位 复盘 换手 缩量 放量 主力 资金流入 炸板 回封 止损 梯队 催化 关键点位 冲高回落 不及预期'.split()
VISUAL = re.compile('看这张图|看这个图|看图|看这里|看这条线|这个位置|这一幕')
TOPICS = {
    '竞价与盘口': ('竞价', '抢筹', '封单', '盘口'),
    '入场与退出': ('低吸', '打板', '止损', '卖点', '买点', '减仓'),
    '量价与筹码': ('换手', '缩量', '放量', '爆量', '筹码'),
    '题材与情绪': ('题材', '情绪', '梯队', '龙头', '催化'),
    '复盘与纪律': ('复盘', '仓位', '交易纪律', '交易体系'),
    '趋势与形态': ('平台', '趋势', '均线', '突破', '回封'),
}


def digest(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def parse(path: Path, root: Path) -> tuple[dict, list[dict], str]:
    """核对声明、标记和顺序，保留正文所在行及完整的时间标记。"""
    raw = path.read_bytes()
    text = raw.decode('utf-8-sig').replace('\r\n', '\n')
    lines = text.splitlines()
    header = re.fullmatch(r'来去由心\s*·\s*(日期待核|\d{4}-\d{2}-\d{2})\s*·\s*vid_([0-9a-f]+)\s*·\s*原文 (\d+) 段', lines[1] if len(lines) > 1 else '')
    if not header or not path.stem.endswith('_vid_' + header[2]):
        raise ValueError('来源标识或头部不匹配')
    date, uid, declared = header.groups()
    marks = list(MARK.finditer(text))
    if not marks or len(marks) != text.count('〔原段') or len(marks) != int(declared):
        raise ValueError('标记不完整或段数不符')
    if lines[2:4] != ['原标记保留。参考时间只用于回找对应版本，剪辑前核对音画。', ''] or text[:marks[0].start()].count('\n') != 4:
        raise ValueError('首段之前有未识别内容')
    rows = []
    gaps = []
    previous = -1
    for i, mark in enumerate(marks):
        end = marks[i + 1].start() if i + 1 < len(marks) else len(text)
        body = text[mark.end():end].strip()
        number = int(mark[1])
        if number <= previous or not body:
            raise ValueError(f'原段 {number} 空白、重复或逆序')
        if number > previous + 1:
            gaps.append([previous + 1, number - 1])
        previous = number
        rows.append(dict(id=f'{uid}:{number}', marker=mark[0], line=text.count('\n', 0, mark.start()) + 1,
                         chars=len(body), sha256=digest(body.encode()), visual=bool(VISUAL.search(body)), text=body))
    normalized = re.sub(r'\s+', '', ''.join(row['text'] for row in rows))
    status = '仅开场白' if re.fullmatch('大家好[，,]?(欢迎来到我的视频)?[。！!]*', normalized) else '短稿待核' if len(normalized) < 200 else '待语义复核'
    doc = dict(id=uid, path=path.relative_to(root).as_posix(), title=lines[0], date=None if date == '日期待核' else date,
               sha256=digest(raw), body_sha256=digest(normalized.encode()), chars=len(normalized),
               segments=len(rows), number_gaps=gaps, visual_segments=sum(r['visual'] for r in rows), status=status)
    return doc, rows, normalized


def shingles(body: str) -> set[int]:
    """以去标点后的连续九字片段筛选近似版本，不据此合并课程。"""
    text = re.sub(r'\W+', '', body)
    return {zlib.crc32(text[i:i + 9].encode()) for i in range(len(text) - 8)}


def near_pairs(bodies: dict[str, str]) -> list[dict]:
    """先用最小散列样本筛查，再计算完整集合的重叠率。"""
    sketches = {key: set(sorted(shingles(body))[:128]) for key, body in bodies.items() if len(body) >= 200}
    pairs = []
    for a, b in combinations(sketches, 2):
        if bodies[a] == bodies[b] or len(sketches[a] & sketches[b]) < 8:
            continue
        left, right = shingles(bodies[a]), shingles(bodies[b])
        overlap = len(left & right) / min(len(left), len(right))
        if overlap >= 0.65:
            pairs.append(dict(ids=[a, b], containment=round(overlap, 4)))
    return pairs


def audit(root: Path, output: Path, sample_ids: list[str], *, full: bool = False,
          variants: dict[str, str] | None = None, preferred: set[str] | None = None) -> dict:
    """每份文件均登记，存在结构错误时保留失败明细并阻止样本发布。"""
    docs, segments, failures = [], [], []
    bodies = {}
    groups = defaultdict(list)
    for path in sorted(root.rglob('*.txt')):
        try:
            doc, rows, body = parse(path, root)
            if doc['id'] in bodies:
                raise ValueError('重复来源 ID')
        except (ValueError, OSError) as error:
            failures.append(dict(path=path.relative_to(root).as_posix(), reason=str(error)))
            continue
        docs.append(doc)
        bodies[doc['id']] = body
        groups[doc['body_sha256']].append(doc['id'])
        segments.extend(rows)
    if not docs:
        raise ValueError('没有可解析的课程')
    duplicates = [ids for ids in groups.values() if len(ids) > 1]
    for doc in docs:
        doc['same_body'] = [uid for uid in groups[doc['body_sha256']] if uid != doc['id']]
    report = dict(version=1, files=len(docs) + len(failures), segments=len(segments), failures=failures,
                  dates=Counter((d['date'] or '日期待核')[:4] for d in docs), status=Counter(d['status'] for d in docs),
                  number_gaps={d['id']: d['number_gaps'] for d in docs if d['number_gaps']},
                  duplicates=duplicates, near=near_pairs(bodies), visual_candidates=sum(r['visual'] for r in segments))
    terms = []
    for term in TERMS:
        hits = [r for r in segments if term in r['text']]
        terms.append(dict(term=term, occurrences=sum(r['text'].count(term) for r in hits),
                          sources=len({r['id'].split(':')[0] for r in hits}), examples=[r['id'] for r in hits[:3]]))
    output.mkdir(parents=True, exist_ok=False)
    for name, data in [('report', report), ('sources', docs), ('terms', terms)]:
        (output / f'{name}.json').write_text(json.dumps(data, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    with (output / 'segments.jsonl').open('w', encoding='utf-8') as stream:
        for row in segments:
            stream.write(json.dumps({k: v for k, v in row.items() if k != 'text'}, ensure_ascii=False) + '\n')
    if failures:
        raise ValueError(f'{len(failures)} 份资料解析失败，见 {output}/report.json')
    if full:
        publish_full(output, docs, segments, groups, variants or {}, preferred or set(), report)
        return report
    selected = {d['id']: d for d in docs if d['id'] in sample_ids}
    if len(selected) != len(sample_ids):
        raise ValueError('样本 ID 缺失或重复')
    primary_ids = {}
    with (output / 'sample.jsonl').open('w', encoding='utf-8') as stream:
        for row in segments:
            uid = row['id'].split(':')[0]
            if uid not in selected:
                continue
            doc = selected[uid]
            key = doc['body_sha256']
            primary = primary_ids.setdefault(key, uid) == uid
            item = dict(**row, source_sha256=doc['sha256'], title=doc['title'], date=doc['date'],
                        terms=[term for term in TERMS if term in row['text']],
                        searchable=primary and doc['chars'] >= 200)
            stream.write(json.dumps(item, ensure_ascii=False) + '\n')
    return report


def publish_full(output: Path, docs: list[dict], segments: list[dict], groups: dict[str, list[str]],
                 variants: dict[str, str], preferred: set[str], report: dict) -> None:
    """保留每个版本的原段，确定可检索版本并给段落打规则标签。"""
    by_id = {doc['id']: doc for doc in docs}
    primary = {
        key: min(ids, key=lambda uid: (uid in variants, uid not in preferred, not by_id[uid]['date'], uid))
        for key, ids in groups.items()
    }
    counts: Counter = Counter()
    tag_counts: Counter = Counter()
    courses: set[str] = set()
    with (output / 'corpus.jsonl').open('x', encoding='utf-8') as stream:
        for row in segments:
            uid = row['id'].split(':', 1)[0]
            doc = by_id[uid]
            status = doc['status']
            canonical = variants.get(uid, primary[doc['body_sha256']])
            reason = '检索' if status == '待语义复核' else status
            if canonical != uid and reason == '检索':
                reason = '已复核近似版本' if uid in variants else '相同正文'
            clean = '\n'.join(' '.join(line.split()) for line in row['text'].splitlines()).strip()
            terms = [term for term in TERMS if term in clean]
            topics = [label for label, words in TOPICS.items() if any(word in clean for word in words)]
            if not topics and not terms:
                topics = [f'课程主题·{label}' for label, words in TOPICS.items()
                          if any(word in doc['title'] for word in words)] or ['片段主题待核']
            tags = terms + topics + (['依赖画面待核'] if row['visual'] else [])
            tags += ['日期待核'] if doc['date'] is None else []
            tags += [reason] if reason != '检索' else []
            counts[reason] += 1
            tag_counts.update(tags)
            if reason == '检索':
                courses.add(uid)
            item = dict(**row, clean=clean, tags=tags, source_sha256=doc['sha256'],
                        title=doc['title'], date=doc['date'], searchable=reason == '检索',
                        disposition=reason, canonical_id=canonical)
            stream.write(json.dumps(item, ensure_ascii=False) + '\n')
    report.update(version=2, indexed_courses=len(courses), dispositions=counts, tags=tag_counts)
    (output / 'report.json').write_text(json.dumps(report, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', required=True, type=Path, help='新建的本地审计版本目录')
    parser.add_argument('--full', action='store_true', help='处理全部逐字稿并生成供网页使用的语料')
    args = parser.parse_args()
    if args.output.resolve().is_relative_to(SOURCE.resolve()):
        parser.error('不能写入原始素材目录')
    sample = json.loads((ROOT / 'evaluation/datasets/corpus-v1/sample.json').read_text(encoding='utf-8'))
    review = json.loads((ROOT / 'knowledge/review.json').read_text(encoding='utf-8'))['variants']
    print(json.dumps(audit(SOURCE, args.output, list(sample), full=args.full, variants=review,
                           preferred=set(sample) - set(review)), ensure_ascii=False, indent=2))


if __name__ == '__main__':
    main()
