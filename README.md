# 来去由心课程知识库

本机课程学习助手。可以用自然中文学习课程、追问战法和练习。网页提供全文与向量混合检索、可展开的课程出处、学习历史和条件对照。正式评测结果见模型测试记录。

## 启动网页研习室

从仓库根目录启动。需要本地课稿、下方的 v1 审计数据、Go 1.27.4、CGO 与 C 编译器，以及构建网页用的 Node.js 和 npm。

```sh
make deps
cp -n .env.example .env
chmod 600 .env
# 在 .env 填写 DEEPSEEK_API_KEY 后启动。
make run
```

打开 `http://127.0.0.1:8787`。Go 内嵌网页，`make run` 会先打包前端再启动后端。也可用 `make frontend` 单独打包前端，或用 `make build` 构建 `.agents.work/build/gpjjv2`。启动时检查原课修订、正文散列和卡片引文，再由 Goose 执行迁移，在单个事务中重建 `data/knowledge.sqlite3` 的样本索引。基础教学卡和关键词查询可离线使用。

可试问“竞价三一要三项都排第一吗？”，再问“给我一道练习”。点击引文序号查看原文。未命中卡片时自动查找原文。可在输入框下切换模式。

- **课程问答**通过本地 Jina 和关键词取证，默认使用 DeepSeek Flash 思考模式生成自然中文讲解，复核使用直答。课程出处默认折叠。匹配的教学卡限定单课范围并补足该卡已核验的原段，模型答复未通过复核时优先使用已核验的卡片解释。
- **混合检索**使用 SQLite FTS5 和本地 Jina 向量，保留关键词首位，在前六条之后追加第一条的相邻原段，最多八条。向量索引缺失或编码器繁忙时提示并回退到三条关键词结果。
- **AI 摘录**使用配置的推理模型从原文中选择一段，前端展示服务端取回的原句。已知教学卡限定同一课引文，附上卡片其余要点。摘录可能不完整或不相关。服务异常时显示候选原文。
- **条件对照**按上海时间核对竞价三一、低位横盘低吸或趋势股平台修复。用户自行标记事实，未接行情，不能据此确认交易动作。表单快照只在本次请求使用。
- 对话默认只保留在当前页。点击「保存对话」后问题、回答和引用会以明文写入本机 SQLite，追加问答后需再次保存。不要保存私人持仓。支持搜索及删除，知识索引更新不会清空历史。

## 本机语义索引

### 推理供应商配置

配置模板默认使用 `INFERENCE_PROVIDER=deepseek`、`DEEPSEEK_MODEL=deepseek-flash` 和 `DEEPSEEK_THINKING=true`，证据复核和摘录使用直答。文件使用 `KEY=VALUE` 格式。显式进程环境优先，修改后重启服务。切换至本机推理可设置 `INFERENCE_PROVIDER=ollama`，默认 Ollama 模型为 `qwen3.5:9b-q4_K_M`。缺少供应商配置时使用 Ollama。

DeepSeek 模式把问题和用于问答的证据发送到官方接口。检索与向量计算在本机完成。密钥仅由后端读取，`.env` 使用本机私有权限保存。

使用已缓存的固定模型和评测环境。新环境需先准备 `evaluation/requirements-macos-arm64.txt` 与对应 Jina 权重，脚本以离线方式运行。

```sh
make index
```

样本、版本筛选或模型修订更改后重新执行，并重启 Go 服务。`data/semantic-v1/` 保存按内容散列命名的可恢复批次与 NumPy 矩阵，当前以精确余弦排序，未启用 sqlite-vec。Go 在首次查询时拉起 Python 子进程。模型缓存默认在 `.agents.work/tasks/model-eval/hf`，可通过 `HF_HOME` 替换。

运行 `make check` 可打包网页并执行 Go 测试和静态检查。没有本机样本时会跳过开发题集成测试。

## 从本地课稿开始

在仓库根目录使用 Python 3.12。原稿位于 `素材/逐课语料/`，由本机保管。审计与教学卡只用标准库，全文检索另需 Python SQLite 支持 FTS5。

```sh
# 仅首次生成。已有 v1 时直接使用后续命令，重新审计请改用新目录。
python3 -B scripts/audit_corpus.py --output data/corpus-audit/v1
python3 -B scripts/study.py
python3 -B scripts/study.py 低吸 --source
python3 -B evaluation/search_sample.py --query '题材持续性' --context
python3 -B evaluation/search_sample.py --dev --context
python3 -B -m unittest discover -s tests -v
```

浏览和检索均支持 `--data 新目录`。目录包含课程原文，所有版本请保留在本机 `data/corpus-audit/` 下，不随仓库发布。修改原稿后应重新生成并复核引用。教学卡只陈述样本中的课程观点，尚未人工审定。

## 进度与复现

- [规划与阶段](规划设计/AI股票知识库规划设计.md) · [语料审计报告](规划设计/语料审计与样本.md) · [教学卡](knowledge/cards.json)
- [模型结果](规划设计/模型本地测试记录.md) · [模型复跑](evaluation/datasets/combo-v1/README.md) · [验收台账](规划设计/问题记录与测试验收.md)
- 回答质量以自然问答 API 的开发回归和固定留出轮次为准。原文摘录和检索覆盖分别登记。

## 备份与验证

用 `python3 -B scripts/backup.py my-first-copy` 在线复制 SQLite 至 `data/backups/my-first-copy.sqlite3`。命令拒绝覆盖同名文件，并执行完整性检查。副本包含手动保存的对话，权限为 0600，未加密。原课、审计数据、模型、卡片、复核记录和向量缓存均独立于 SQLite，需另行保管。只在停服且另有当前库副本时才进行人工恢复。

启动服务后，使用 `python3 -B evaluation/benchmark_web.py .agents.work/web-check.json` 可检查真实混合检索。结果文件必须不存在。开发题不替代留出题或业务验收。
