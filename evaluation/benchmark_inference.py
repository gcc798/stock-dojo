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
from urllib.error import URLError
from urllib.request import urlopen

from benchmark_study import ROOT, query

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
            for case in cases:
                row = query(case)
                rows.append(row)
                rss = subprocess.check_output(["ps", "-axo", "pid=,ppid=,rss="], text=True)
                processes = [tuple(map(int, line.split())) for line in rss.splitlines()]
                row["local_rss_kib"] = {
                    "go": sum(rss for process, _, rss in processes if process == pid),
                    "child": sum(rss for _, parent, rss in processes if parent == pid),
                }
                print(profile, row["id"], row["status"], row["seconds"], row["usage"], flush=True)
                # 每题落盘，保留进程中断前已经完成的结果。
                path = args.output.with_suffix(".tmp")
                path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
                path.replace(args.output)


if __name__ == "__main__":
    main()
