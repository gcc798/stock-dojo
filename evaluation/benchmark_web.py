"""通过网页接口测量开发题的原段召回，避免误将教学卡命中计入检索。"""

import argparse
import json
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    if args.output.exists():
        parser.error('输出已存在，请选择新的结果路径')
    questions = json.loads((ROOT / 'evaluation/datasets/pilot-v1/questions.json').read_text(encoding='utf-8'))
    results = []
    for item in questions:
        if not item['evidence']:
            continue
        request = urllib.request.Request(
            'http://127.0.0.1:8787/api/ask',
            json.dumps({'question': item['question'], 'mode': 'search'}).encode(),
            {'Content-Type': 'application/json'},
        )
        start = time.perf_counter()
        with urllib.request.urlopen(request, timeout=55) as response:
            answer = json.load(response)
        if not answer['Message'].startswith('本地混合检索'):
            raise RuntimeError(f"{item['id']} 未使用混合检索")
        ids = [row['ID'] for row in answer['Sources']]
        hit = [bool(set(group).intersection(ids)) for group in item['evidence']]
        results.append(dict(id=item['id'], ids=ids, hits=hit, seconds=round(time.perf_counter()-start, 3)))
        print(results[-1], flush=True)
    with args.output.open('x', encoding='utf-8') as stream:
        json.dump(results, stream, ensure_ascii=False, indent=2)
        stream.write('\n')


if __name__ == '__main__':
    main()
