"""测试通用多来源知识导入工具的切分、幂等更新与删除逻辑。"""

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / 'scripts'))
import ingest_knowledge  # noqa: E402


class IngestKnowledgeTest(unittest.TestCase):
    def test_ingest_update_and_remove(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            src = root / 'review.md'
            out = root / 'extra'
            src.write_text('# 科技主线复盘\n\n## 大盘观察\n缩量微跌先防守，不硬顶压力位。\n\n## 个股纪律\n后排拉升看修复出局。\n', encoding='utf-8')

            docs, chunks = ingest_knowledge.ingest(src, out, 'review', ['复盘', '科技'])
            self.assertEqual(docs, 1)
            self.assertEqual(chunks, 2)

            rows = [json.loads(line) for line in (out / 'passages.jsonl').read_text(encoding='utf-8').splitlines()]
            self.assertEqual(rows[0]['title'], '科技主线复盘')
            self.assertEqual(rows[0]['source_type'], 'review')
            self.assertEqual(rows[0]['tags'], ['复盘', '科技'])
            doc_id = rows[0]['canonical_id']
            self.assertTrue(doc_id.startswith('ext_'))

            # 修改原文档后再次导入应幂等覆盖旧片段，不产生重复数据。
            src.write_text('# 科技主线复盘\n\n## 总结\n今天看前排封单变化。\n', encoding='utf-8')
            docs2, chunks2 = ingest_knowledge.ingest(src, out, 'review', ['复盘'])
            self.assertEqual((docs2, chunks2), (1, 1))
            rows2 = [json.loads(line) for line in (out / 'passages.jsonl').read_text(encoding='utf-8').splitlines()]
            self.assertEqual(len(rows2), 1)
            self.assertIn('前排封单变化', rows2[0]['text'])

            # 按文档 ID 移除后应清空对应片段。
            removed = ingest_knowledge.remove_doc(out, doc_id)
            self.assertEqual(removed, 1)
            self.assertEqual((out / 'passages.jsonl').read_text(encoding='utf-8').strip(), '')


if __name__ == '__main__':
    unittest.main()
