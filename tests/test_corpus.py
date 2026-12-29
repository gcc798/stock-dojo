"""验证原段身份、异常隔离、去重和审计可复现性。"""

import json
import tempfile
import unittest
from pathlib import Path

from scripts.study import verify
from scripts.audit_corpus import ROOT, audit, near_pairs, parse


class CorpusTest(unittest.TestCase):
    def setUp(self) -> None:
        work = ROOT / '.agents.work/tasks/corpus-tests'
        work.mkdir(parents=True, exist_ok=True)
        temp = tempfile.TemporaryDirectory(dir=work)
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.source = self.root / 'source'
        self.source.mkdir()

    def write(self, uid: str, parts: list[tuple[int, str]]) -> Path:
        path = self.source / f'示例_vid_{uid}.txt'
        text = (f'示例\n来去由心 · 日期待核 · vid_{uid} · 原文 {len(parts)} 段\n'
                '原标记保留。参考时间只用于回找对应版本，剪辑前核对音画。\n\n')
        for number, body in parts:
            text += f'〔原段 {number} · 原标 00:00 · 测试〕\n{body}\n\n'
        path.write_text(text, encoding='utf-8')
        return path

    def test_gaps(self) -> None:
        path = self.write('abc', [(1, '并非一定'), (4, '不能放量')])
        doc, rows, _ = parse(path, self.source)
        self.assertEqual(doc['number_gaps'], [[0, 0], [2, 3]])
        self.assertEqual([row['id'] for row in rows], ['abc:1', 'abc:4'])
        self.assertIsNone(doc['date'])
        self.assertEqual(rows[1]['text'], '不能放量')

    def test_block_corrupt_sources(self) -> None:
        self.write('a', [(0, '测试')])
        self.write('b', [(1, '甲'), (1, '乙')])
        self.write('c', [(0, '')])
        bad = self.write('d', [(0, '段落')])
        bad.write_text(bad.read_text().replace('原文 1', '原文 2'))
        out = self.root / 'invalid'
        with self.assertRaises(ValueError):
            audit(self.source, out, ['a'])
        self.assertEqual(len(json.loads((out / 'report.json').read_text())['failures']), 3)
        self.assertFalse((out / 'sample.jsonl').exists())

    def test_exclusions_and_repeat(self) -> None:
        self.write('a', [(0, '低吸条件' * 60)])
        self.write('b', [(1, '低吸 条件' * 60)])
        self.write('c', [(0, '大家好')])
        self.write('d', [(0, '看这张图')])
        out = self.root / 'one'
        report = audit(self.source, out, list('abcd'))
        self.assertEqual(report['duplicates'], [['a', 'b']])
        rows = [json.loads(line) for line in (out / 'sample.jsonl').read_text().splitlines()]
        self.assertEqual([r['searchable'] for r in rows], [True, False, False, False])
        self.assertTrue(rows[-1]['visual'])
        with self.assertRaises(FileExistsError):
            audit(self.source, out, list('abcd'))
        other = self.root / 'two'
        audit(self.source, other, list('abcd'))
        for path in out.iterdir():
            self.assertEqual(path.read_bytes(), (other / path.name).read_bytes())

    def test_citation_integrity(self) -> None:
        path = self.write('a', [(3, '不能放量' * 60)])
        out = self.root / 'audit'
        audit(self.source, out, ['a'])
        revision = json.loads((out / 'sources.json').read_text())[0]['sha256']
        reference = {'passage_id': 'a:3', 'source_revision': revision, 'quote': '不能放量'}
        cards = [{'points': [{'label': '条件', 'text': '解释', 'evidence': [reference]}]}]
        verify(out, cards, self.source)
        with self.assertRaisesRegex(ValueError, '证据校验失败'):
            invalid = {**reference, 'quote': '必须放量'}
            verify(out, [{'points': [{'evidence': [invalid]}]}], self.source)
        path.write_text(path.read_text().replace('不能', '必须'))
        with self.assertRaisesRegex(ValueError, '来源发生变化'):
            verify(out, cards, self.source)

    def test_full_publication_keeps_archives_and_tags(self) -> None:
        text = '看这张图，低吸时不能  忽略题材。' * 20
        self.write('a', [(0, text)])
        self.write('b', [(0, text)])
        self.write('c', [(0, '大家好')])
        out = self.root / 'full'
        report = audit(self.source, out, [], full=True, preferred={'b'})
        rows = [json.loads(line) for line in (out / 'corpus.jsonl').read_text().splitlines()]
        self.assertEqual(report['dispositions'], {'相同正文': 1, '检索': 1, '仅开场白': 1})
        self.assertEqual([row['canonical_id'] for row in rows], ['b', 'b', 'c'])
        self.assertEqual(rows[1]['text'], text)
        self.assertIn('不能 忽略', rows[1]['clean'])
        self.assertIn('依赖画面待核', rows[1]['tags'])
        self.assertIn('题材与情绪', rows[1]['tags'])

    def test_near_versions(self) -> None:
        body = ''.join(f'第{i}个样本' for i in range(100))
        pairs = near_pairs({'a': body, 'b': body + '补充', 'c': '其他' * 200})
        self.assertEqual([p['ids'] for p in pairs], [['a', 'b']])


if __name__ == '__main__':
    unittest.main()
