# 本地模型初筛 pilot-v1

本轮从已标年份的课程中取 20 份。包含 5 份用于标注证据的课程和 15 份按文件名散列固定抽取的背景课程。固定保留问题引用的原段，同时每 5 段抽取一段背景，各段最多保留 1800 字符。课程清单与原文件散列见 [manifest.json](manifest.json)。原始正文从本地素材读取。

[questions.json](questions.json) 包含 12 道初筛题。P01–P10 有标注证据，P11–P12 测试资料与行情不足的情况。证据组内命中任意一个段号视为覆盖。标签由 Codex 根据课稿整理，后续可人工复核等价段。这个初筛集与规划中的 60 道业务题和其中 12 道留出题分别维护。

运行器用精确余弦距离比较各模型，报告有答案题的平均 Recall@20 和 MRR@10。生成对照使用固定证据包，结果文件保留回答和耗时，质量由逐题复核后登记。耗时只适用于相同样本和运行负载。

```sh
python3 evaluation/run_pilot.py embedding qwen3-embedding:0.6b evaluation/runs/E04-repeat.json
```
