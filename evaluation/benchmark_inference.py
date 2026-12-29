"""对同一批网页问答比较本地 Qwen 与 DeepSeek，报告可见回答和用量。"""

import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import signal
import subprocess
import time
import threading
from urllib.error import URLError
from urllib.request import urlopen

from benchmark_study import ROOT, memory_samples, query

DATASET = ROOT / "evaluation/datasets/web-study-v2/holdout.json"
PROFILES = {
    "qwen": ("ollama", "qwen3.5:9b-q4_K_M", False),
    "flash": ("deepseek", "deepseek-flash", False),
    "pro": ("deepseek", "deepseek-v4-pro", False),
    "flash-think": ("deepseek", "deepseek-flash", True),
}


@contextmanager
def server(binary: Path, profile: str):
    """顺序启动本地网页服务，退出后归还监听端口。"""
    provider, model, thinking = PROFILES[profile]
    env = {
        **os.environ, "INFERENCE_PROVIDER": provider,
        "DEEPSEEK_THINKING": str(thinking).lower(),
        ("OLLAMA_MODEL" if provider == "ollama" else "DEEPSEEK_MODEL"): model,
    }
    proc = subprocess.Popen([str(binary.resolve())], cwd=ROOT, env=env)
    try:
        for _ in range(60):
            if proc.poll() is not None:
                raise RuntimeError(f"{profile} 服务启动失败")
            try:
                with urlopen("http://127.0.0.1:8787/api/catalog", timeout=1):
                    break
            except URLError:
                time.sleep(.25)
        else:
            raise RuntimeError(f"{profile} 服务等待超时")
        yield proc.pid
    finally:
        if proc.poll() is None:
            proc.send_signal(signal.SIGINT)
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.terminate()
                proc.wait(timeout=5)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("profiles", nargs="+", choices=PROFILES)
    parser.add_argument("--dataset", type=Path, default=DATASET)
    parser.add_argument("--sample-memory", action="store_true", help="每秒同步采样 Go 和本地模型进程 RSS")
    args = parser.parse_args()
    if args.output.exists():
        parser.error("结果文件已存在")
    dataset = args.dataset.read_bytes()
    cases = json.loads(dataset)
    report = {"dataset_sha256": hashlib.sha256(dataset).hexdigest(), "runs": []}
    for profile in args.profiles:
        with server(args.binary, profile) as pid:
            provider, model, thinking = PROFILES[profile]
            rows = []
            report["runs"].append({
                "profile": profile, "provider": provider, "model": model, "thinking": thinking, "rows": rows,
            })
            stop = threading.Event()
            samples: list[list[int]] = []
            sampler = None
            if args.sample_memory:
                sampler = threading.Thread(target=memory_samples, args=(pid, stop, samples))
                sampler.start()
            try:
                for case in cases:
                    row = query(case)
                    rss = subprocess.check_output(["ps", "-axo", "pid=,ppid=,rss="], text=True)
                    processes = [tuple(map(int, line.split())) for line in rss.splitlines()]
                    row["local_rss_kib"] = {
                        "go": sum(size for process, _, size in processes if process == pid),
                        "child": sum(size for _, parent, size in processes if parent == pid),
                    }
                    rows.append(row)
                    print(profile, row["id"], row["status"], row["seconds"], row["usage"], flush=True)
                    # 每题落盘，保留进程中断前已经完成的结果。
                    save_report(args.output, report)
            finally:
                if sampler is not None:
                    stop.set()
                    sampler.join()
                    report["runs"][-1]["memory_samples_kib"] = samples
                    save_report(args.output, report)


def save_report(output: Path, report: dict) -> None:
    """原子更新评测报告。"""
    path = output.with_suffix(".tmp")
    path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    path.replace(output)


if __name__ == "__main__":
    main()
