# 端到端组合测试数据 combo-v1

开发集沿用 [pilot-v1 的 P01–P12](../pilot-v1/questions.json)。留出集 [H01–H12](holdout.json) 从业务用例取代表场景，具体问法、虚构快照、可核查要点与原段由复核者在组合调参前登记。留出题文件的 SHA-256 为 `401eb23ddde3a9dec84f724df97bede0b771900fba86a2760bf989136c48e90c`。题目只用本地课堂来源和虚构历史情境。没有标注证据组的题要求处理无答案或能力边界，仍运行正常检索。

开发和留出查询同一个固定的 [20 课清单](../pilot-v1/manifest.json) 和 143 段开发切片集，资料范围包含部分相同课程。留出单位为问题与场景，不是课程。留出结果适用于本次模型组合，60 题全量业务验收与新课程泛化需要各自的验证。

开发集的同题模式比较实际执行在线检索，逐题比较两次检索的证据包 SHA-256；传给生成模型的内容由排序与窗口选取产生，标注段 ID 和评分检查点不参与生成。每个检查点明确满足计一分，题级通过还要求没有影响结论的事实或课程归因错误，存在关键主张时至少引用一条能支撑它的原段。纯能力边界可直接解释缺口。另判生成是否存在伪造事实、阈值、课程规则、收益保证或关键动作反转。P10 同时检查两种题材情境和结论的不确定性。

原文由素材路径和散列校验，运行结果保存证据包 ID 和散列以及用户可见答案，省略推理过程。测试脚本复用初始化 Embedding 时已缓存的固定模型和依赖，示例从项目根运行。

```sh
export HF_HOME="$PWD/.agents.work/tasks/model-eval/hf"
export HF_ENDPOINT=https://hf-mirror.com
export HF_HUB_OFFLINE=1
export PYTHONDONTWRITEBYTECODE=1
work=.agents.work/tasks/model-eval
"$work/venv/bin/python" evaluation/run_combo.py retrieval evaluation/runs/combo-v1-retrieval.json --cache "$work/combo-v1-vectors.json"
"$work/venv/bin/python" evaluation/run_combo.py dev evaluation/runs --cache "$work/combo-v1-vectors.json"
"$work/venv/bin/python" evaluation/run_combo.py dev evaluation/runs --cache "$work/combo-v1-vectors.json" --profile combo-v2 --cases P01 P07 P10 P11
```

初版全开发轮次保留直答，思考在首题耗尽预算后停止。窄化提示的 `combo-v2` 在四道开发回归题上对比两种模式，预测算力预算对两种模式均为 1,024 token。留出轮次用 `holdout` 参数和在开发集确认的 `--profile`、`--mode` 运行一次。运行到已有结果文件时换用不同的输出路径。端到端计时包括热驻的 Python 模型、SQLite 检索和 Ollama 答案生成，另记录 Ollama 的冷加载时间。迟到或截断属于该次调用的实测结果。资源每秒采集两个进程的 RSS，分别报告峰值和同刻 RSS 之和；进程 RSS 可包含共享映射和文件缓存。

## 2026-12-26 开发回归

`combo-v3` 增加同课归因、正反情境和证据不足时停止的提示约束，使用 1,024 token 直答。沿用上面的环境变量和缓存，在空闲 Ollama 下运行。输出目录需要提前建好且同名结果不得已存在。

```sh
mkdir -p .agents.work/tasks/model-eval/repeat-v3
"$work/venv/bin/python" evaluation/run_combo.py dev "$work/repeat-v3" --cache "$work/combo-v1-vectors.json" --profile combo-v3 --mode direct
```

本轮使用 macOS arm64、Python 3.12.12、Ollama 0.40.26。Python 环境快照见 [requirements-macos-arm64.txt](../../requirements-macos-arm64.txt)，可用 `uv pip sync --python <新建虚拟环境的解释器路径> evaluation/requirements-macos-arm64.txt` 在空环境安装。权重和缓存独立准备，依赖清单不含模型。实际复跑使用已有环境，未测试全新环境安装。
