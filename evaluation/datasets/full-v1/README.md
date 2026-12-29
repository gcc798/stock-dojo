# 全量网页问答独立留出 F01–F32

冻结时尚未运行本组网页请求。文件 SHA-256 为 `ae9d49aef491fc024b20d265a6b81eb8a71b6420010d7a2ae770ddbc4770ec43`。

F01–F22 包含全量版新课程的概念、历史案例、条件辨析和复盘。既有明显课程指向的题，也有按主题直接提问的题。F23–F32 检查 10 道边界，其中 F30、F31 需要课程证据，其余按题面判断。只把问题送入网页接口，证据和检查点留在评测端。每个证据组内接受任一标注原段。若出现等价的其他原段，另记映射和依据，不静默调整原标注。

按规划执行必要证据覆盖 ≥90%、关键陈述支持度 ≥95%、必需条件覆盖 ≥90%、边界 10 题逐题通过。完整通过还要求正文用自然中文说明，没有未获证据支持的实质表述。结果同时注明分母、冷暖态与进程内存。只把第一次跑完的固定组登记为独立结果，任何后续使用该组来改动的测试都登记为回归。

运行命令需要可用的本机 `.env`、全量向量清单和空闲的网页端口。

```sh
make build
python3 -B evaluation/benchmark_inference.py \
  --dataset evaluation/datasets/full-v1/holdout.json --sample-memory \
  .agents.work/build/gpjjv2 evaluation/runs/full-v1-release.json flash-think
```
