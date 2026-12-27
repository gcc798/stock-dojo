"""对真实网页问答 API 测量答案、证据、耗时和进程内存。"""

import argparse
import hashlib
import json
import subprocess
import threading
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
API = "http://127.0.0.1:8787/api/ask"
OLLAMA = "http://127.0.0.1:11434"
MODEL = "qwen3.5:9b-q4_K_M"
REVISION = "dd76d535f5447ca3897a9c893fb1e612ead98192"


def memory_samples(go_pid: int, stop: threading.Event, samples: list[list[int]]) -> None:
    """同时记录 Go、其 Python 子进程和 Ollama 推理进程的 RSS，单位 KiB。"""
    while not stop.is_set():
        listing = subprocess.check_output(
            ["ps", "-axo", "pid=,ppid=,rss=,comm="], text=True, timeout=5,
        )
        go = jina = qwen = 0
        for line in listing.splitlines():
            pid, parent, rss, command = line.split(None, 3)
            if int(pid) == go_pid:
                go = int(rss)
            if int(parent) == go_pid and "python" in command.lower():
                jina += int(rss)
            if command.endswith("/llama-server"):
                qwen += int(rss)
        samples.append([go, jina, qwen])
        stop.wait(1)


def query(case: dict) -> dict:
    """通过网页默认模式请求问答；留出标签只留在评测端。"""
    payload = {"question": case["question"], "mode": "study"}
    request = urllib.request.Request(
        API, json.dumps(payload).encode(), {"Content-Type": "application/json"},
    )
    start = time.perf_counter()
    with urllib.request.urlopen(request, timeout=120) as response:
        answer = json.load(response)
        return {
            "id": case["id"],
            "status": response.headers.get("X-Study-Result"),
            "retrieval": response.headers.get("X-Study-Retrieval"),
            "scope": [item for item in response.headers.get("X-Study-Evidence", "").split(",") if item],
            "seconds": round(time.perf_counter() - start, 4),
            "usage": {
                name: int(response.headers.get(header, "0"))
                for name, header in {
                    "cache_hit": "X-Study-Cache-Hit",
                    "cache_miss": "X-Study-Cache-Miss",
                    "output": "X-Study-Output-Tokens",
                    "calls": "X-Study-Billed-Calls",
                }.items()
            },
            "message": answer["Message"],
            "points": [point[:3] for point in (answer["Points"] or [])],
            "sources": [source["ID"] for source in (answer["Sources"] or [])],
        }


def read_service(path: str) -> dict:
    """读取本地模型版本和列表。"""
    with urllib.request.urlopen(OLLAMA + path, timeout=5) as response:
        return json.load(response)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("split", choices=["dev", "holdout", "release"])
    parser.add_argument("output", type=Path)
    parser.add_argument("--pid", required=True, type=int, help="实际提供网页 API 的 Go 进程 ID")
    parser.add_argument("--cases", nargs="+", help="开发集或已用留出集的定向复测")
    args = parser.parse_args()
    if args.output.exists():
        parser.error("输出文件已存在")
    name = {
        "dev": "pilot-v1/questions.json",
        "holdout": "combo-v1/holdout.json",
        "release": "web-study-v2/holdout.json",
    }[args.split]
    path = ROOT / "evaluation/datasets" / name
    data = path.read_bytes()
    cases = json.loads(data)
    if args.cases:
        if args.split == "release" or not set(args.cases) <= {case["id"] for case in cases}:
            parser.error("新留出轮次必须跑完整分组；定向复测必须使用已有题号")
        cases = [case for case in cases if case["id"] in args.cases]
    model = next(item for item in read_service("/api/tags")["models"] if item["name"] == MODEL)
    metadata = {
        "split": args.split, "questions_sha256": hashlib.sha256(data).hexdigest(),
        "jina_revision": REVISION, "model": MODEL, "model_digest": model["digest"],
        "ollama_version": read_service("/api/version")["version"],
        "loaded_before": [item["name"] for item in read_service("/api/ps")["models"]],
    }
    rows = []
    samples = []
    stop = threading.Event()
    sampler = threading.Thread(target=memory_samples, args=(args.pid, stop, samples))
    swap = ["sysctl", "-n", "vm.swapusage"]
    before = subprocess.check_output(swap, text=True, timeout=5).strip()
    sampler.start()
    try:
        for case in cases:
            row = query(case)
            rows.append(row)
            print(row["id"], row["status"], row["seconds"], row["sources"], flush=True)
    finally:
        stop.set()
        sampler.join()
    if not samples or max(row[0] for row in samples) == 0:
        raise RuntimeError("没有采到网页服务的进程内存，请核对 PID")
    after = subprocess.check_output(swap, text=True, timeout=5).strip()
    report = {
        **metadata, "rows": rows,
        "memory": {"rss_kib": samples, "interval_seconds": 1, "swap_before": before, "swap_after": after},
    }
    with args.output.open("x", encoding="utf-8") as stream:
        json.dump(report, stream, ensure_ascii=False, indent=2)
        stream.write("\n")


if __name__ == "__main__":
    main()
