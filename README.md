# 来去由心课程知识库

本机个人炒股知识库与拟人化学习研习室。以“来去由心”406 份直播逐字稿为知识来源，沉淀为**顶层思想总纲 + 跨课专题知识库 + 6,094 段全量原段索引**，支持用第一人称自然中文与“来去由心”多轮对话，系统学习炒股思想体系，并可口述或粘贴盘面、大盘、板块、个股与持仓情况展开推演讨论。

## 启动网页研习室

从仓库根目录启动。需要本地课稿、下方的语料与向量索引、Go 1.27.4、CGO 与 C 编译器，以及构建网页用的 Node.js 和 npm。

```sh
make deps
cp -n .env.example .env
chmod 600 .env
# 在 .env 填写 DEEPSEEK_API_KEY 后启动。
make run
```

打开 `http://127.0.0.1:8787`。Go 内嵌网页，`make run` 会先打包前端再启动后端。也可用 `make frontend` 单独打包前端，或用 `make build` 构建 `.agents.work/build/gpjjv2`。启动时核对全量语料与向量清单、原课修订、正文散列、思想总纲（`knowledge/mind.json`）、跨课专题（`knowledge/topics.json`）与卡片引文，再由 Goose 执行迁移，在单个事务中重建 SQLite 的原段、标签和 FTS5 索引。

可以直接提问学习，也可以直接粘贴一段今天的大盘、题材、个股或持仓情况一起推演，并支持连续多轮追问。点击回复下方的「课程出处」可按需展开对应逐字稿原文与行号。

- **和心哥对话（默认，SSE 流式）**：通过本机 Jina 向量与 SQLite FTS5 进行**跨课混合检索**（自动去重同课不同日期副本；点名《某课》时锁定单课），结合 [mind.json](knowledge/mind.json) 思想总纲、[topics.json](knowledge/topics.json) 跨课专题与多轮对话历史，以“来去由心”第一人称流式生成自然中文回复。盘面信息不全时自然追问关键维度，信息够用时区分课程底层逻辑与当下盘面推演；不接实时行情，不编造价格，不做收益保证。
- **仅查课程原文**：直接执行本地跨课混合检索，快速返回相关逐字稿原段供核对；向量索引缺失或编码器繁忙时自动降级关键词检索。
- **思想体系目录**：展示六层核心交易框架与 12 个跨课专题，点击任意专题直接开聊。
- **会话自动持久化与复用**：每个会话及逐轮问答都会在完成后自动写入本机 SQLite（`chat_sessions` / `chat_turns`），刷新或重启服务后自动恢复，支持重命名、搜索、删除以及打开任意历史会话继续多轮追问；知识索引重建不会清空历史会话。

## 本机语义索引

### 推理供应商配置

配置模板默认使用 `INFERENCE_PROVIDER=deepseek`、`DEEPSEEK_MODEL=deepseek-flash` 和 `DEEPSEEK_THINKING=true`，证据复核和摘录使用直答。文件使用 `KEY=VALUE` 格式。显式进程环境优先，修改后重启服务。切换至本机推理可设置 `INFERENCE_PROVIDER=ollama`，默认 Ollama 模型为 `qwen3.5:9b-q4_K_M`。缺少供应商配置时使用 Ollama。

DeepSeek 模式把问题和用于问答的证据发送到官方接口。检索与向量计算在本机完成。密钥仅由后端读取，`.env` 使用本机私有权限保存。

使用已缓存的固定模型和评测环境。新环境需先准备 `evaluation/requirements-macos-arm64.txt` 与对应 Jina 权重，脚本以离线方式运行。

```sh
make index
```

语料、版本筛选或模型修订更改后重新执行，并重启 Go 服务。`data/semantic-v1/` 保存按内容散列命名的可恢复批次与 NumPy 矩阵，使用精确余弦排序。Go 在首次查询时拉起本地 Python CPU 编码器。Apple Silicon 可在构建阶段传入 `--device mps`，部署时查询方式相同。模型缓存默认在 `.agents.work/tasks/model-eval/hf`，可通过 `HF_HOME` 替换。

运行 `make check` 可打包网页并执行 Go 测试和静态检查。没有本机样本时会跳过开发题集成测试。

## 从本地课稿构建全量语料

在仓库根目录使用 Python 3.12。原稿位于 `素材/逐课语料/`，由本机保管。审计与教学卡只用标准库，全文检索另需 Python SQLite 支持 FTS5。

```sh
# 首次生成全量版本。已存在时用新版本目录导入，保留已有版本。
python3 -B scripts/audit_corpus.py --full --output data/corpus-audit/full-v1
make index
make run
```

全量版保留原始文字、课稿校验、原段标记和行号。清洗仅规范段内空白，主题、关键词以及画面依赖和日期待核状态按规则标记。相同正文、已复核的近似版本、仅开场白和短稿仍可定位，活跃检索使用选定版本。未复核的近似候选保留各自版本。

首次向量构建完成后，服务默认使用 `full-v1`。增量更新时用新的目录运行审计、构建和校对，再通过显式进程环境 `GPJJ_CORPUS_DIR=data/corpus-audit/新版本` 启动。可临时指定 `data/corpus-audit/v1` 回到旧样本，历史对话保留在同一 SQLite 文件中。

旧样本的开发工具仍可独立使用。

```sh
# 仅在没有旧样本审计时生成 v1。
python3 -B scripts/audit_corpus.py --output data/corpus-audit/v1
python3 -B scripts/study.py
python3 -B scripts/study.py 低吸 --source
python3 -B evaluation/search_sample.py --query '题材持续性' --context
python3 -B evaluation/search_sample.py --dev --context
python3 -B -m unittest discover -s tests -v
```

浏览和检索均支持 `--data 新目录`。目录包含课程原文，所有版本请保留在本机 `data/corpus-audit/` 下，不随仓库发布。修改原稿后应重新生成并复核引用。教学卡只陈述样本中的课程观点，尚未人工审定。

## 写入其他来源的知识（文章、复盘、笔记等）

知识库支持除逐字稿外的任意 Markdown / 纯文本来源（类型支持 `article` 文章、`note` 笔记、`review` 复盘、`report` 研报、`transcript` 逐字稿）：

```sh
python3 -B scripts/ingest_knowledge.py --input <文件或目录> --type article --tags 复盘,主线
make index
make run
```

导入结果保存在本机 `data/knowledge-extra/passages.jsonl`（默认不纳入 Git），重复导入同一文件会自动幂等更新对应片段；重启后即可在对话中被混合检索并带来源类型标签展示在「参考依据」中。

## 进度与复现

- [规划与阶段](规划设计/AI股票知识库规划设计.md) · [思想总纲](knowledge/mind.json) · [跨课专题](knowledge/topics.json) · [语料审计报告](规划设计/语料审计与样本.md) · [教学卡](knowledge/cards.json)
- 使用 `python3 -B scripts/build_topics.py` 校验 `mind.json` 与 `topics.json` 的结构及全部跨课原段引用。
- [模型结果](规划设计/模型本地测试记录.md) · [模型复跑](evaluation/datasets/combo-v1/README.md) · [验收台账](规划设计/问题记录与测试验收.md)

## 备份与验证

用 `python3 -B scripts/backup.py my-first-copy` 在线复制 SQLite 至 `data/backups/my-first-copy.sqlite3`。命令拒绝覆盖同名文件，并执行完整性检查。副本包含手动保存的对话，权限为 0600，未加密。原课、审计数据、模型、卡片、复核记录和向量缓存均独立于 SQLite，需另行保管。只在停服且另有当前库副本时才进行人工恢复。

启动服务后，使用 `python3 -B evaluation/benchmark_web.py .agents.work/web-check.json` 可检查真实混合检索。结果文件必须不存在。开发题不替代留出题或业务验收。
