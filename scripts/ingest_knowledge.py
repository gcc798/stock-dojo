"""通用多来源知识导入工具：将 Markdown/纯文本文章、笔记、复盘或研报切分并写入本机扩展知识库。"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_OUTPUT = ROOT / 'data/knowledge-extra'
DEFAULT_MASTER = 'laiquyouxin'
ALLOWED_TYPES = ('article', 'note', 'review', 'report', 'transcript')
SUPPORTED_SUFFIXES = {'.md', '.markdown', '.txt'}

HEADING_RE = re.compile(r'^(#{1,4})\s+(.+?)\s*$')
MULTI_SPACE_RE = re.compile(r'[ \t]+')


def normalize_text(text: str) -> str:
    """仅规范段内多余空白，保留原文用词、数字与否定表述。"""
    lines = [MULTI_SPACE_RE.sub(' ', line).strip() for line in text.replace('\r\n', '\n').split('\n')]
    return '\n'.join(line for line in lines if line)


def extract_title(path: Path, raw_lines: list[str]) -> str:
    """优先使用首个一级标题，缺省时回退文件名。"""
    for line in raw_lines[:20]:
        match = re.match(r'^#\s+(.+?)\s*$', line.strip())
        if match:
            return match.group(1).strip()
    return path.stem


def split_document(
    path: Path,
    source_type: str,
    tags: list[str],
    doc_id: str,
    master_id: str = DEFAULT_MASTER,
    target_chars: int = 600,
    max_chars: int = 1000,
) -> list[dict[str, object]]:
    """按标题与自然段切分文档，为每个知识片段记录来源类型、行号与散列。"""
    raw = path.read_text(encoding='utf-8')
    raw_lines = raw.replace('\r\n', '\n').split('\n')
    title = extract_title(path, raw_lines)

    # 1：先按空行和标题行聚合成带起始行号的自然块。
    blocks: list[tuple[int, str, str]] = []
    current_heading = title
    buf: list[str] = []
    start_line = 1

    def flush_block() -> None:
        nonlocal buf
        text = '\n'.join(buf).strip()
        if text:
            blocks.append((start_line, current_heading, text))
        buf = []

    for idx, raw_line in enumerate(raw_lines, start=1):
        stripped = raw_line.strip()
        if not stripped:
            flush_block()
            continue
        heading = HEADING_RE.match(stripped)
        if heading:
            flush_block()
            current_heading = heading.group(2).strip()
            continue
        if not buf:
            start_line = idx
        buf.append(stripped)
    flush_block()

    # 2：在标题边界内按目标长度合并短段，并对超长单段按句号切分。
    chunks: list[tuple[int, str, str]] = []
    cur_line = 1
    cur_heading = title
    cur_parts: list[str] = []
    cur_len = 0

    def flush_chunk() -> None:
        nonlocal cur_parts, cur_len
        if cur_parts:
            chunks.append((cur_line, cur_heading, '\n'.join(cur_parts)))
            cur_parts = []
            cur_len = 0

    for line_no, heading, text in blocks:
        if cur_parts and (heading != cur_heading or cur_len + len(text) > target_chars):
            flush_chunk()
        if len(text) > max_chars:
            flush_chunk()
            sentences = re.split(r'(?<=[。！？!?])', text)
            part = ''
            for sent in sentences:
                if part and len(part) + len(sent) > max_chars:
                    chunks.append((line_no, heading, part.strip()))
                    part = sent
                else:
                    part += sent
            if part.strip():
                chunks.append((line_no, heading, part.strip()))
            continue
        if not cur_parts:
            cur_line = line_no
            cur_heading = heading
        cur_parts.append(text)
        cur_len += len(text)
    flush_chunk()

    passages: list[dict[str, object]] = []
    for seg_idx, (line_no, heading, text) in enumerate(chunks):
        clean = normalize_text(text)
        if not clean:
            continue
        passages.append({
            'id': f'{doc_id}:{seg_idx}',
            'title': title,
            'marker': f'{source_type} · {heading}',
            'line': line_no,
            'text': text,
            'clean': clean,
            'master_id': master_id,
            'source_type': source_type,
            'tags': tags,
            'sha256': hashlib.sha256(text.encode('utf-8')).hexdigest(),
            'canonical_id': doc_id,
            'searchable': True,
        })
    return passages


def make_doc_id(path: Path, base: Path, master_id: str = DEFAULT_MASTER) -> str:
    """按大师标识与规范化相对路径生成稳定的外部文档前缀 ID，避免不同大师导入同名文档冲突。"""
    try:
        rel = path.resolve().relative_to(base.resolve()).as_posix()
    except ValueError:
        rel = path.name
    raw = rel if master_id == DEFAULT_MASTER else f'{master_id}:{rel}'
    digest = hashlib.sha256(raw.encode('utf-8')).hexdigest()[:10]
    return f'ext_{digest}'


def load_existing(path: Path) -> list[dict[str, object]]:
    """读取已存在的扩展知识片段列表。"""
    if not path.is_file():
        return []
    with path.open(encoding='utf-8') as stream:
        return [json.loads(line) for line in stream if line.strip()]


def write_jsonl_atomic(path: Path, rows: list[dict[str, object]]) -> None:
    """原子写入 JSONL 文件，防止中断损坏已有扩展知识库。"""
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix('.tmp')
    with tmp.open('w', encoding='utf-8') as stream:
        for row in rows:
            stream.write(json.dumps(row, ensure_ascii=False) + '\n')
    tmp.replace(path)


def collect_files(target: Path) -> list[Path]:
    """收集目标文件或目录下所有支持的 Markdown/TXT 文档。"""
    if target.is_file():
        if target.suffix.lower() not in SUPPORTED_SUFFIXES:
            raise ValueError(f'暂仅支持 Markdown/TXT 文件: {target}')
        return [target]
    if target.is_dir():
        return sorted(p for p in target.rglob('*') if p.is_file() and p.suffix.lower() in SUPPORTED_SUFFIXES)
    raise FileNotFoundError(f'输入路径不存在: {target}')


def ingest(
    input_path: Path,
    output_dir: Path,
    source_type: str,
    tags: list[str],
    master_id: str = DEFAULT_MASTER,
) -> tuple[int, int]:
    """导入或更新指定路径下的知识文档到目标大师知识库，返回（文档数，写入片段数）。"""
    files = collect_files(input_path)
    base = input_path.parent if input_path.is_file() else input_path
    out_file = output_dir / 'passages.jsonl'
    existing = load_existing(out_file)

    new_doc_ids: set[str] = set()
    new_rows: list[dict[str, object]] = []
    for file_path in files:
        doc_id = make_doc_id(file_path, base, master_id=master_id)
        new_doc_ids.add(doc_id)
        new_rows.extend(split_document(file_path, source_type, tags, doc_id, master_id=master_id))

    merged = [row for row in existing if str(row.get('canonical_id', '')) not in new_doc_ids]
    merged.extend(new_rows)
    write_jsonl_atomic(out_file, merged)
    return len(files), len(new_rows)


def remove_doc(output_dir: Path, doc_id: str) -> int:
    """按文档 ID 移除对应的全部扩展知识片段，返回移除条数。"""
    out_file = output_dir / 'passages.jsonl'
    existing = load_existing(out_file)
    kept = [row for row in existing if str(row.get('canonical_id', '')) != doc_id]
    removed = len(existing) - len(kept)
    write_jsonl_atomic(out_file, kept)
    return removed


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--input', type=Path, help='待导入的 Markdown/TXT 文件或目录')
    parser.add_argument('--master', dest='master_id', default=DEFAULT_MASTER, help='归属大师 ID（默认 laiquyouxin）')
    parser.add_argument('--type', dest='source_type', choices=ALLOWED_TYPES, default='note', help='知识来源类型')
    parser.add_argument('--tags', default='', help='可选标签，逗号分隔，例如 复盘,科技主线')
    parser.add_argument('--output', type=Path, default=DEFAULT_OUTPUT, help='扩展知识库输出目录')
    parser.add_argument('--remove', metavar='DOC_ID', help='按文档 ID 移除已导入的知识片段')
    args = parser.parse_args()

    if args.remove:
        removed = remove_doc(args.output, args.remove)
        print(f'已移除 {removed} 条知识片段（文档 {args.remove}）。如启用向量检索，请重新运行 make index。')
        return
    if not args.input:
        parser.error('请提供 --input <文件或目录> 或 --remove <DOC_ID>')

    tags = [t.strip() for t in args.tags.split(',') if t.strip()]
    doc_count, chunk_count = ingest(args.input, args.output, args.source_type, tags, master_id=args.master_id)
    print(f'已导入 {doc_count} 份文档、共 {chunk_count} 条知识片段（大师={args.master_id}）至 {args.output / "passages.jsonl"}。')
    print('提示：执行 make index 更新向量索引后，重启 make run 即可在对话中检索这些新知识。')


if __name__ == '__main__':
    main()
