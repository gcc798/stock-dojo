"""本地 Jina 向量索引与单并发查询进程，使用标准输入输出交换 JSON 行。"""

import argparse
import hashlib
import json
import os
import sys
from pathlib import Path

import numpy as np

from run_combo import EMBEDDING, REVISION, ROOT
from run_pilot import load_hf_encoder

CACHE = ROOT / 'data/semantic-v1'


def unit_vectors(values: list[list[float]]) -> np.ndarray:
    """仅接收有限的 1024 维非零向量。"""
    matrix = np.asarray(values, dtype=np.float32)
    if matrix.ndim != 2 or matrix.shape[1] != 1024 or not np.isfinite(matrix).all():
        raise ValueError('嵌入输出形状或数值异常')
    norms = np.linalg.norm(matrix, axis=1, keepdims=True)
    if np.any(norms == 0) or not np.isfinite(norms).all():
        raise ValueError('无效向量范数')
    return matrix / norms


def documents(data: Path) -> dict[str, str]:
    """全量版使用清洗文本并自动合并扩展知识库，样本版继续兼容既有向量。"""
    full = data / 'corpus.jsonl'
    if full.is_file():
        with full.open(encoding='utf-8') as stream:
            docs = {r['id']: r['title'] + '\n' + r['clean'] for r in map(json.loads, stream)
                    if r['searchable']}
        extra = ROOT / 'data/knowledge-extra/passages.jsonl'
        if extra.is_file():
            with extra.open(encoding='utf-8') as stream:
                for line in stream:
                    if not line.strip():
                        continue
                    r = json.loads(line)
                    if r.get('searchable', True):
                        docs[r['id']] = r['title'] + '\n' + (r.get('clean') or r['text'])
        return docs
    variants = json.loads((ROOT / 'knowledge/review.json').read_text(encoding='utf-8'))['variants']
    with (data / 'sample.jsonl').open(encoding='utf-8') as stream:
        return {r['id']: r['title'] + '\n' + r['text'] for r in map(json.loads, stream)
                if r['searchable'] and r['id'].split(':')[0] not in variants}


def build_batches(docs: dict[str, str], device: str, shard: tuple[int, int] | None) -> list[Path]:
    """按稳定批次缓存归一化向量。MPS 从末端处理较大批量，可与 CPU 分片并行。"""
    keys = list(docs)
    batches: list[tuple[Path, list[str]]] = []
    for offset in range(0, len(keys), 4):
        if shard and (offset // 4) % shard[1] != shard[0]:
            continue
        texts = [docs[key] for key in keys[offset:offset + 4]]
        token = hashlib.sha256(json.dumps([REVISION, texts]).encode()).hexdigest()
        batches.append((CACHE / f'batch-{token}.npy', texts))
    pending = list(reversed(batches)) if device == 'mps' else batches
    step = 4 if device == 'mps' else 1
    encode = None
    processed = 0
    for offset in range(0, len(pending), step):
        window = [(path, texts) for path, texts in pending[offset:offset + step] if not path.exists()]
        if not window:
            continue
        if encode is None:
            encode, _ = load_hf_encoder(EMBEDDING, REVISION, device)
        values, _ = encode([text for _, texts in window for text in texts], query=False)
        matrix = unit_vectors(values)
        start = 0
        for path, texts in window:
            end = start + len(texts)
            tmp = path.with_suffix(f'.{os.getpid()}.tmp.npy')
            np.save(tmp, matrix[start:end])
            tmp.replace(path)
            start = end
        processed += start
        if processed // 80 != (processed - start) // 80:
            print(f'{device} 新增 {processed} 段', file=sys.stderr, flush=True)
    return [path for path, _ in batches]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['build', 'serve'])
    full = ROOT / 'data/corpus-audit/full-v1'
    default_data = full if (full / 'corpus.jsonl').is_file() else ROOT / 'data/corpus-audit/v1'
    parser.add_argument('--data', type=Path, default=os.environ.get('STOCK_DOJO_CORPUS_DIR', default_data))
    parser.add_argument('--shard', metavar='序号/份数', help='仅预计算该份批次，从 1 开始；全部完成后执行普通 build')
    parser.add_argument('--device', choices=['cpu', 'mps'], default='cpu', help='索引构建设备，网页查询仍使用 CPU')
    args = parser.parse_args()
    shard = None
    if args.shard:
        try:
            number, total = map(int, args.shard.split('/'))
            if args.action != 'build' or not 1 <= number <= total or total < 2:
                raise ValueError
            shard = (number - 1, total)
        except ValueError:
            parser.error('--shard 仅用于 build，格式如 1/4')
    os.environ['HF_HUB_OFFLINE'] = '1'
    os.environ.setdefault('HF_HOME', str(ROOT / '.agents.work/tasks/model-eval/hf'))
    docs = documents(args.data)
    if not docs:
        raise SystemExit('没有可向量化的原段')
    keys = list(docs)
    fingerprint = hashlib.sha256(json.dumps([REVISION, docs], ensure_ascii=False).encode()).hexdigest()
    path = CACHE / f'{fingerprint}.npy'
    if args.action == 'serve' and not path.exists():
        raise SystemExit('无匹配向量索引，请先执行 build')
    if args.action == 'build':
        CACHE.mkdir(mode=0o700, parents=True, exist_ok=True)
        batches = build_batches(docs, args.device, shard)
        if shard:
            print(f'分片 {args.shard} 完成，共 {len(batches)} 批')
            return
        matrix = np.concatenate([np.load(part, allow_pickle=False) for part in batches])
        if matrix.shape != (len(keys), 1024) or not np.isfinite(matrix).all():
            raise ValueError('索引不完整')
        tmp = path.with_suffix(f'.{os.getpid()}.tmp.npy')
        np.save(tmp, matrix)
        tmp.replace(path)
        corpus_path = args.data / 'corpus.jsonl'
        if corpus_path.is_file():
            manifest = {
                'corpus_sha256': hashlib.sha256(corpus_path.read_bytes()).hexdigest(),
                'matrix': path.name, 'bytes': path.stat().st_size, 'rows': len(keys),
                'dimensions': 1024, 'model': EMBEDDING, 'revision': REVISION,
            }
            extra_path = ROOT / 'data/knowledge-extra/passages.jsonl'
            if extra_path.is_file():
                manifest['extra_sha256'] = hashlib.sha256(extra_path.read_bytes()).hexdigest()
            draft = args.data / f'vectors.{os.getpid()}.tmp'
            draft.write_text(json.dumps(manifest, indent=2) + '\n', encoding='utf-8')
            draft.replace(args.data / 'vectors.json')
        print(path.name)
        return
    matrix = np.load(path, allow_pickle=False)
    if matrix.shape != (len(keys), 1024) or not np.isfinite(matrix).all():
        raise ValueError('索引维度或数值错误')
    encode, _ = load_hf_encoder(EMBEDDING, REVISION, 'cpu')
    for line in sys.stdin:
        question = json.loads(line)
        if not isinstance(question, str) or not 0 < len(question) <= 500:
            raise ValueError('问题格式异常')
        query, _ = encode([question], query=True)
        scores = matrix @ unit_vectors(query)[0]
        print(json.dumps([keys[i] for i in np.argsort(-scores, kind='stable')[:30]]), flush=True)


if __name__ == '__main__':
    main()
