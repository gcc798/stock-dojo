"""对固定课程样本运行本地向量与生成模型初筛，保存可复核的运行数据。"""

import argparse
import hashlib
import json
import math
import os
import re
import resource
import statistics
import sys
import time
import urllib.request
from functools import partial
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DATA = ROOT / "evaluation/datasets/pilot-v1"
API = "http://127.0.0.1:11434"
PREFIX = "Instruct: Retrieve passages that answer the question, including necessary conditions and exceptions.\nQuery: "


def call(path, payload=None):
    """调用本机 Ollama，并返回墙钟耗时。"""
    body = json.dumps(payload).encode() if payload is not None else None
    request = urllib.request.Request(API + path, data=body, headers={"Content-Type": "application/json"})
    start = time.perf_counter()
    with urllib.request.urlopen(request, timeout=240) as response:
        result = json.load(response)
    return result, time.perf_counter() - start


def load_data():
    """固定课程身份及内容散列，保留段号，避免重跑时静默更换语料。"""
    questions = json.loads((DATA / "questions.json").read_text())
    required = {
        item
        for question in questions
        for item in [*question.get("context", []), *sum(question["evidence"], [])]
    }
    files = sorted((ROOT / "素材/逐课语料/2025").glob("*.txt"))
    anchors = {item.split(":")[0] for item in required}
    manifest_file = DATA / "manifest.json"
    if manifest_file.exists():
        manifest = json.loads(manifest_file.read_text())
    else:
        related = [p for p in files if p.stem.rsplit("_", 1)[-1] in anchors]
        background = [p for p in files if p not in related]
        chosen = related + sorted(background, key=lambda p: hashlib.sha256(p.name.encode()).hexdigest())[:20-len(related)]
        manifest = [
            {"path": str(path.relative_to(ROOT)), "sha256": hashlib.sha256(path.read_bytes()).hexdigest()}
            for path in chosen
        ]
        manifest_file.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n")
    corpus = {}
    for source in manifest:
        path = ROOT / source["path"]
        raw = path.read_bytes()
        if hashlib.sha256(raw).hexdigest() != source["sha256"]:
            raise ValueError(f"课程修订与清单不一致：{path.name}")
        content = raw.decode("utf-8")
        title = content.splitlines()[0]
        source_id = path.stem.rsplit("_", 1)[-1]
        parts = re.split(r"^〔原段 (\d+) .*?〕\s*\n", content, flags=re.M)
        for number, paragraph in zip(parts[1::2], parts[2::2]):
            key = f"{source_id}:{number}"
            # 标注段全部保留，其他课程段做固定抽样，控制初筛成本。
            if key in required or int(number) % 5 == 0:
                corpus[key] = f"{title}\n{paragraph.strip()[:1800]}"
    if missing := required - corpus.keys():
        raise ValueError(f"无法定位证据：{sorted(missing)}")
    return questions, corpus


def ollama_embed(model, texts, *, query):
    if query:
        texts = [PREFIX + text for text in texts]
    result, seconds = call("/api/embed", {
        "model": model, "input": texts, "truncate": False, "keep_alive": "5m",
    })
    return result["embeddings"], seconds


def normalize(vector):
    norm = math.sqrt(math.fsum(value * value for value in vector))
    if not math.isfinite(norm) or norm == 0:
        raise ValueError("向量范数无效")
    return [value / norm for value in vector]


def evaluate_embedding(encode, questions, corpus):
    """用固定语料执行精确余弦排序，记录证据组召回和热态延迟。"""
    documents = list(corpus.values())
    started = time.perf_counter()
    vectors = []
    for i in range(0, len(documents), 4):
        batch, _ = encode(documents[i:i + 4], query=False)
        vectors.extend(normalize(v) for v in batch)
    index_seconds = time.perf_counter() - started
    durations, results = [], []
    for i in range(24):
        query = questions[i % len(questions)]
        query_vectors, embed_seconds = encode([query["question"]], query=True)
        vector = normalize(query_vectors[0])
        start = time.perf_counter()
        ranked = sorted(
            zip(corpus, vectors),
            key=lambda pair: (-sum(a * b for a, b in zip(vector, pair[1], strict=True)), pair[0]),
        )
        durations.append(embed_seconds + time.perf_counter() - start)
        if i >= len(questions):
            continue
        top = [key for key, _ in ranked[:20]]
        groups = query["evidence"]
        hits = sum(bool(set(group) & set(top)) for group in groups)
        relevant = set(sum(groups, []))
        rank = next((n for n, key in enumerate(top[:10], 1) if key in relevant), None)
        results.append({
            "id": query["id"], "top20": top, "evidence_groups": len(groups),
            "hits": hits, "rr10": 1 / rank if rank else 0,
        })
    answered = [row for row in results if row["evidence_groups"]]
    return {
        "dimension": len(vectors[0]), "indexed": len(vectors), "index_seconds": index_seconds,
        "recall20": statistics.mean(row["hits"]/row["evidence_groups"] for row in answered),
        "mrr10": statistics.mean(row["rr10"] for row in answered),
        "query_p50": statistics.median(durations),
        "query_p95": sorted(durations)[math.ceil(.95 * len(durations)) - 1],
        "query_seconds": durations, "results": results,
    }


def load_hf_encoder(model_name, revision, device):
    """按固定修订加载本地编码器，返回编码函数及加载耗时。"""
    from huggingface_hub import snapshot_download

    jina = model_name == "jinaai/jina-embeddings-v5-text-small"
    patterns = [
        "*.json", "*.py", "*.txt", "*.model", "model.safetensors",
        "1_Pooling/*", "adapters/*",
    ]
    folder = snapshot_download(model_name, revision=revision, allow_patterns=patterns, max_workers=2)
    start = time.perf_counter()
    if jina:
        import torch
        from transformers import AutoModel

        model = AutoModel.from_pretrained(
            folder, trust_remote_code=True, local_files_only=True, dtype=torch.float32,
        ).to(device)
    else:
        from sentence_transformers import SentenceTransformer

        model = SentenceTransformer(folder, device=device, local_files_only=True)
    setup_seconds = time.perf_counter() - start

    def encode(texts, *, query):
        start_encode = time.perf_counter()
        if jina:
            raw = model.encode(texts=texts, task="retrieval", prompt_name="query" if query else "document")
        else:
            # Granite 的官方配置对查询和文档使用空前缀。
            raw = model.encode(texts, show_progress_bar=False)
        return raw.tolist(), time.perf_counter() - start_encode

    return encode, setup_seconds


def evaluate_hf(args, questions, corpus):
    """按固定修订在本机加载官方模型，使用对应的检索模式。"""
    from importlib.metadata import version

    encode, setup_seconds = load_hf_encoder(args.model, args.revision, args.device)
    results = evaluate_embedding(encode, questions, corpus)
    peak_rss = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
    return {
        "model": args.model, "digest": args.revision,
        "runtime": {name: version(name) for name in ("torch", "transformers", "sentence-transformers")},
        "device": args.device, "endpoint": os.getenv("HF_ENDPOINT", "https://huggingface.co"),
        "setup_seconds": setup_seconds, "requested_precision": "float32",
        "process_peak_rss_bytes": peak_rss if sys.platform == "darwin" else peak_rss * 1024,
        **results,
    }


def evaluate_chat(model, questions, corpus):
    """在固定证据包上记录用户可见回答，并保留逐题耗时。"""
    results = []
    for question in questions:
        ids = list(dict.fromkeys(sum(question["evidence"], []) + question.get("context", [])))
        evidence = "\n\n".join(f"[{key}] {corpus[key]}" for key in ids)
        output, seconds = call("/api/chat", {
            "model": model, "stream": False, "think": False, "keep_alive": "5m",
            "options": {"num_ctx": 8192, "num_predict": 2048, "temperature": 0, "seed": 42},
            "messages": [
                {"role": "system", "content": "你是中文课程知识助手。仅依据给定课程原段答题，注明段ID。缺少事实或证据就说明缺什么。用简明中文回答，不虚构行情和阈值。"},
                {"role": "user", "content": f"课程证据：\n{evidence}\n\n问题：{question['question']}"},
            ],
        })
        results.append({
            "id": question["id"], "answer": output["message"]["content"], "seconds": seconds,
            "input_tokens": output.get("prompt_eval_count"), "output_tokens": output.get("eval_count"),
            "done_reason": output.get("done_reason"), "checks": question["checks"],
            "load_seconds": output.get("load_duration", 0) / 1e9,
        })
    return {"results": results, "seconds_p50": statistics.median(row["seconds"] for row in results)}


def main():
    """逐个评测候选并写入独立报告。"""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("kind", choices=["embedding", "hf-embedding", "chat"])
    parser.add_argument("model")
    parser.add_argument("output", type=Path)
    parser.add_argument("--revision")
    parser.add_argument("--device", default="cpu")
    args = parser.parse_args()
    if args.output.exists():
        parser.error("输出文件已存在，请为复测指定新文件")
    questions, corpus = load_data()
    common = {
        "dataset": "pilot-v1", "kind": args.kind,
        "questions_sha256": hashlib.sha256((DATA / "questions.json").read_bytes()).hexdigest(),
    }
    if args.kind == "hf-embedding":
        if not args.revision:
            parser.error("Hugging Face 模型必须指定完整修订")
        run = {**common, **evaluate_hf(args, questions, corpus)}
        args.output.write_text(json.dumps(run, ensure_ascii=False, indent=2) + "\n")
        print({key: value for key, value in run.items() if key not in {"results", "query_seconds"}}, flush=True)
        return
    tags, _ = call("/api/tags")
    spec = next(item for item in tags["models"] if item["name"] == args.model)
    try:
        if args.kind == "embedding":
            results = evaluate_embedding(partial(ollama_embed, args.model), questions, corpus)
        else:
            results = evaluate_chat(args.model, questions, corpus)
        loaded, _ = call("/api/ps")
        resident = [
            {key: item.get(key) for key in ("size", "size_vram", "context_length")}
            for item in loaded["models"]
            if item.get("name") == args.model
        ]
        run = {
            **common, "model": args.model, "digest": spec["digest"],
            "details": {k: v for k, v in spec["details"].items() if k != "parent_model"},
            "runtime": call("/api/version")[0], "ollama_resident_snapshot": resident, **results,
        }
        args.output.write_text(json.dumps(run, ensure_ascii=False, indent=2) + "\n")
        print({key: value for key, value in run.items() if key not in {"results", "query_seconds"}}, flush=True)
    finally:
        endpoint = "/api/embed" if args.kind == "embedding" else "/api/generate"
        call(endpoint, {"model": args.model, "keep_alive": 0})


if __name__ == "__main__":
    main()
