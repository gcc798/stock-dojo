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


def documents() -> dict[str, str]:
    """与网页使用相同的样本与近似版本排除表。"""
    variants = json.loads((ROOT / 'knowledge/review.json').read_text(encoding='utf-8'))['variants']
    with (ROOT / 'data/corpus-audit/v1/sample.jsonl').open(encoding='utf-8') as stream:
        return {r['id']: r['title'] + '\n' + r['text'] for r in map(json.loads, stream)
                if r['searchable'] and r['id'].split(':')[0] not in variants}


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['build', 'serve'])
    args = parser.parse_args()
    os.environ['HF_HUB_OFFLINE'] = '1'
    os.environ.setdefault('HF_HOME', str(ROOT / '.agents.work/tasks/model-eval/hf'))
    docs = documents()
    keys = list(docs)
    fingerprint = hashlib.sha256(json.dumps([REVISION, docs], ensure_ascii=False).encode()).hexdigest()
    path = CACHE / f'{fingerprint}.npy'
    if args.action == 'serve' and not path.exists():
        raise SystemExit('无匹配向量索引，请先执行 build')
    encode, _ = load_hf_encoder(EMBEDDING, REVISION, 'cpu')
    if args.action == 'build':
        CACHE.mkdir(mode=0o700, parents=True, exist_ok=True)
        batches = []
        for offset in range(0, len(keys), 4):
            batch = keys[offset:offset + 4]
            token = hashlib.sha256(json.dumps([REVISION, [docs[k] for k in batch]]).encode()).hexdigest()
            part = CACHE / f'batch-{token}.npy'
            if not part.exists():
                values, _ = encode([docs[k] for k in batch], query=False)
                tmp = part.with_suffix('.tmp.npy')
                np.save(tmp, unit_vectors(values))
                tmp.replace(part)
            batches.append(np.load(part, allow_pickle=False))
            if offset % 40 == 0:
                print(f'{offset + len(batch)}/{len(keys)}', file=sys.stderr, flush=True)
        matrix = np.concatenate(batches)
        if matrix.shape != (len(keys), 1024) or not np.isfinite(matrix).all():
            raise ValueError('索引不完整')
        tmp = path.with_suffix('.tmp.npy')
        np.save(tmp, matrix)
        tmp.replace(path)
        print(path.name)
        return
    matrix = np.load(path, allow_pickle=False)
    if matrix.shape != (len(keys), 1024) or not np.isfinite(matrix).all():
        raise ValueError('索引维度或数值错误')
    for line in sys.stdin:
        question = json.loads(line)
        if not isinstance(question, str) or not 0 < len(question) <= 500:
            raise ValueError('问题格式异常')
        query, _ = encode([question], query=True)
        scores = matrix @ unit_vectors(query)[0]
        print(json.dumps([keys[i] for i in np.argsort(-scores, kind='stable')[:30]]), flush=True)


if __name__ == '__main__':
    main()
