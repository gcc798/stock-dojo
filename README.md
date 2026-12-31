# 股道研习室（`stock-dojo`）· 多大师股票知识库与分析 Agent 平台

一个**开箱可用**的本机多大师个人股票知识库与拟人化分析平台（内置首位大师「来去由心」，支持按目录无限扩展更多流派大师）。

> **声明**：本项目为个人学习整理与开源工程实践项目，非任何机构或个人官方出品；行情数据与推演分析仅供学习交流参考，不构成任何投资建议或收益保证。

- **实用价值**：融合多来源交易知识库（逐字稿 + 外部文章/复盘/笔记扩展）与免费 A 股盘中实时/盘后多维行情，以第一人称自然中文陪你系统学战法、拆解个股涨跌原因、推演大盘与持仓，并自动沉淀本地股票码表、会话历史与个人长期记忆。
- **工程与学习价值**：代码结构清晰精简，完整实现了 **全局只读单例 `Runtime`、`ToolRegistry`、磁盘 `skills/*/SKILL.md` 三层渐进式按需加载与热更新、热窗口 + 惰性滚动摘要压缩、跨会话长期记忆、混合检索与结构化运行日志**，既可直接日常使用，也适合系统学习垂直领域 Agent 工程实现。

---

## 一、核心能力一览

| 能力模块 | 说明 |
| :--- | :--- |
| **第一人称自然对话（SSE 流式）** | 融合 [`masters/laiquyouxin/mind.json`](masters/laiquyouxin/mind.json) 六层思想总纲、[`topics.json`](masters/laiquyouxin/topics.json) 12 个跨来源专题与全文/语义混合检索，自然对话而非机械拼接原文；标题旁折叠展示「盘面快照」与「参考依据」 |
| **盘中实时 / 盘后个股涨跌归因** | 问“300059 / 东财 / 宁王今天为什么跌”时，Agent 自主核验代码 → 拉取 5 维免费公开盘面（实时价、分时节奏、近 20 日 K、宽基指数、涨停炸板情绪池、所属板块、龙虎榜、公告新闻）→ 联动知识库按四层大局观拆解 |
| **静态数据自沉淀（越用越快）** | 首次识别的新股票代码、俗称别名（如“宁王→300750”）、行业概念、主营画像与已收盘日 K 线永久落库 SQLite，下次 0ms 命中不再问模型 |
| **磁盘 `SKILL.md` 按需加载与热更新** | [`skills/`](skills/) 目录存放标准 `SKILL.md`；启动仅扫元数据索引，命中时按需加载正文，直接编辑 Markdown 下一轮即生效，无需重编译 |
| **会话持久化 + 滚动摘要压缩** | 每轮问答自动存入 SQLite；超过热窗口（4 轮）且攒满批次（4 轮）后自动滚动压缩历史纪要，既防长对话遗忘关键持仓成本，又保护 DeepSeek 前缀缓存命中率 |
| **跨会话长期记忆（透明可控）** | 支持对话自动沉淀及左侧栏「长期记忆」面板手动增删你的交易风格、盯盘条件、关注方向与风控纪律 |
| **多大师独立知识库 + 换位大师看这轮** | 按 [`masters/<id>/`](masters/README.md) 目录隔离每位大师的思想总纲、专题与知识库（防不同流派串味）；会话按大师独立绑定，股票码表与长期记忆全局共享，支持一键将纯客观盘面转给另一位大师独立点评 |
| **运行日志** | 中文事件、英文级别和字段名。按 `文件路径:行号` 定位调用点，按 `[r-0001]` 串联一次请求的决策、工具耗时和 Token 用量 |

---

## 二、5 分钟快速启动

### 1. 环境准备

| 依赖 | 要求 | 用途 |
| :--- | :--- | :--- |
| **Go** | `1.27.4`（含 CGO 与 C 编译器，macOS 需 Xcode CLT） | 编译 Go 后端与 SQLite FTS5 |
| **Node.js / npm** | Node 20+ | 构建嵌入式 React 前端（`web/dist`） |
| **Python**（可选） | Python 3.12+ | 构建语料审计、外部文档导入及本机 Jina 向量索引（不建向量也可直接走 FTS5 全文检索启动） |

### 2. 安装前端依赖、配置密钥并启动

```sh
# 1. 安装前端锁定依赖
make deps

# 2. 初始化本机环境变量文件
cp -n .env.example .env
chmod 600 .env
# 用编辑器打开 .env，填入你的 DEEPSEEK_API_KEY（或改为 INFERENCE_PROVIDER=ollama 使用本机模型）

# 3. 打包前端、编译并启动服务
make run
```

浏览器打开 **`http://127.0.0.1:8787`** 即可开始对话。

服务器运行请参阅 [服务器部署与验收](docs/09-服务器部署与验收.md)。

> **零素材开箱即跑**：刚 `git clone` 下来没有本机全量逐字稿语料时，程序会自动从 `masters/` 下的思想总纲与专题目录生成内置种子知识库并自动创建 `data/` 目录，填好 API Key 后可直接聊天、查 A 股实时/盘后行情、体验完整多步 Agent 与记忆系统；后续可随时用 `scripts/ingest_knowledge.py` 导入你自己的 Markdown/TXT 文档扩充知识库。

### 3. 环境变量配置一览（`.env` 或进程环境变量）

显式进程环境变量优先级高于 `.env`，修改 `.env` 后重启服务生效：

| 变量名 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `INFERENCE_PROVIDER` | `deepseek`（无配置时回退 `ollama`） | 推理供应商：`deepseek`（推荐，支持完整流式 Tool Calling）或 `ollama`（本机离线） |
| `DEEPSEEK_API_KEY` | 无 | DeepSeek API 密钥（仅后端读取，绝不打印到日志或发往前端） |
| `DEEPSEEK_MODEL` | `deepseek-flash` | DeepSeek 模型名 |
| `DEEPSEEK_THINKING` | `true` | 是否开启思考链（摘要压缩与摘录校验自动关闭思考以提速降本） |
| `OLLAMA_MODEL` | `qwen3.5:9b-q4_K_M` | 本地 Ollama 模型名 |
| `LOG_LEVEL` | `info` | 运行日志级别：`debug` / `info` / `warn` / `error` |
| `GPJJ_ADDR` | `127.0.0.1:8787` | 服务监听地址（端口被占用时可临时改如 `GPJJ_ADDR=127.0.0.1:18787 make run`） |
| `GPJJ_CORPUS_DIR` | 自动优先 `full-v1`，其次 `v1` | 手动指定启动加载的语料版本目录 |
| `GPJJ_PYTHON` | `.agents.work/tasks/model-eval/venv/bin/python` | 本地 Jina 向量编码器 Python 解释器路径 |

---

## 三、准备与扩展知识库数据

### 1. 从本地逐字稿构建全量语料与向量索引

原始逐字稿由本机保管在 `素材/逐课语料/`（已 `.gitignore`，不入 Git）：

```sh
# 生成审计后的结构化全量语料
python3 -B scripts/audit_corpus.py --full --output data/corpus-audit/full-v1

# 构建本机 Jina 语义向量索引（首次需按 evaluation/requirements-macos-arm64.txt 准备 Python 离线环境与权重）
make index

# 校验思想总纲与跨来源专题引文完整性
python3 -B scripts/build_topics.py
```

### 2. 导入其他来源的知识（文章 / 复盘 / 笔记 / 研报）

支持将任意 Markdown / 纯文本导入本机多来源扩展库（`--type` 支持 `article` / `note` / `review` / `report` / `transcript`）：

```sh
python3 -B scripts/ingest_knowledge.py --master laiquyouxin --input <文件或目录> --type review --tags 复盘,主线
make index   # 若已启用向量索引则同步更新；未建向量也会自动走 FTS5 检索
make run
```

接入第二位大师（如趋势派、价值派）的完整 3 步说明见 [`masters/README.md`](masters/README.md)。

### 3. 备份与全量校验

```sh
# 在线备份 SQLite（含全部历史会话、滚动摘要、长期记忆与股票码表，不覆盖同名文件）
python3 -B scripts/backup.py my-backup-01

# 执行前端构建 + Go 测试 + go vet + diff 规范检查
make check

# 并发竞态检查（验证单例 Runtime 与缓存并发安全）
go test -tags sqlite_fts5 -race ./...
```

---

## 四、深入学习：工程架构文档与代码精读路线

如果你想系统学习本项目的 Agent、记忆压缩与检索工程实现，建议按以下顺序阅读三篇核心工程指南与源码：

### 正式工程与设计取舍指南（与当前代码 100% 同步）

1. **[01 · Agent 架构与并发设计](docs/01-Agent架构与并发设计.md)**
   - 端到端请求流图、为什么 `Runtime` 可以全局只读单例多用户并发不串台、多步 Function Calling 与防死循环护栏、如何新增一个原子 Tool。
2. **[02 · Skill 按需加载与上下文记忆压缩策略](docs/02-Skill加载与上下文记忆策略.md)**
   - 磁盘 `skills/*/SKILL.md` 三层渐进式按需加载与 `mtime` 热更新、`load_skill` 动态解锁工具、三层记忆体系、**热窗口 + 惰性批次滚动摘要 vs Prompt Cache 命中率 + 乐观锁**的真实工程取舍。
3. **[03 · 知识库、行情数据与可观测性设计](docs/03-知识库与行情数据设计.md)**
   - 三层知识结构、为什么 6,000+ 片段选 SQLite FTS5 + NumPy 精确余弦 RRF 融合而非重型向量库、免费 A 股双源行情与静态数据自沉淀、SQLite 无物理外键表结构、以及如何读懂终端中文 `[r-0001]` 日志流水。

配置后台采集、大师重评与飞书私聊时，可参考 [实战看板部署步骤](docs/05-实战看板后台采集与飞书推送设计.md#服务器启用步骤)。

共享行情、实时报价工具和金十接入见 [技术实现与联调](docs/07-共享行情与金十技术实现.md)。

后台代码的职责划分、包依赖与 Agent 工具组织见 [后台开发约束](docs/后台开发约束.md)。

### 推荐 6 步源码精读顺序

1. [`main.go`](main.go) + [`bootstrap.go`](bootstrap.go) — 看懂依赖如何“只装配一次”以及中文 `slog` 处理器。
2. [`skills/stock-analysis/SKILL.md`](skills/stock-analysis/SKILL.md) — 直观感受磁盘 Skill 的 Frontmatter 元数据与操作 SOP。
3. [`internal/agent/types.go`](internal/agent/types.go) + [`registry.go`](internal/agent/registry.go) + [`skill_loader.go`](internal/agent/skill_loader.go) — 理解核心抽象、工具注册表与按需热加载实现。
4. [`internal/agent/runtime.go`](internal/agent/runtime.go) + [`memory.go`](internal/agent/memory.go) — 吃透 Agent 多步循环、只读单例并发隔离与惰性滚动摘要压缩。
5. [`internal/agent/tool_registration.go`](internal/agent/tool_registration.go) + [`internal/market/client.go`](internal/market/client.go) — 看原子工具如何把本地 SQLite 缓存、免费行情接口与知识库串联起来。
6. [`internal/retrieval/hybrid.go`](internal/retrieval/hybrid.go) + [`internal/store/`](internal/store/) — 看混合检索 RRF 融合、降级策略与 Goose 迁移管理。

---

## 五、目录结构速查

```text
.
├── main.go / bootstrap.go / server.go / *_api.go / chat.go  # 启动装配、HTTP 资源入口与共用对话流程
├── internal/
│   ├── agent/          # Agent 运行时引擎（Runtime、Tools、SkillRegistry、SKILL.md 加载器、ContextManager）
│   ├── knowledge/      # 知识库模型、思想总纲、专题匹配、条件对照
│   ├── market/         # 免费 A 股双源行情客户端、分时情绪特征提取与代码识别
│   ├── retrieval/      # FTS5 + Jina 混合检索、DeepSeek/Ollama 流式推理与 Tool Calling
│   └── store/          # SQLite 存储与 Goose 迁移（索引、会话、摘要、长期记忆、股票码表/日K）
├── masters/            # 多大师配置目录（按 masters/<id>/ 隔离 mind.json 与 topics.json，扩展指南见 masters/README.md）
├── skills/             # 磁盘领域技能目录（SKILL.md，按需加载 + 修改即热更新）
├── knowledge/          # 可选人工核验教学卡与修订清单（cards.json、review.json）
├── web/                # React 19 + TypeScript + Vite 前端源码（构建后嵌入 Go 二进制）
├── docs/               # 正式工程架构与原理解析指南（推荐首先阅读）
├── scripts/            # Python 离线数据脚本（语料审计、外部知识导入、专题校验、在线备份）
├── evaluation/         # 本机 Jina 向量服务（semantic.py）与开发样例集
├── tests/              # Python 脚本单元测试
├── data/               # [本机私有，不入 Git] SQLite 数据库、语料审计、向量矩阵与扩展知识库
└── 素材/               # [本机私有，不入 Git] 原始逐字稿素材
```

---

## 六、常见排障 FAQ

- **端口 8787 已被占用**：用 `GPJJ_ADDR=127.0.0.1:18787 make run` 切换端口启动，或先停掉旧进程再启动。
- **修改了 `skills/*/SKILL.md` 后需要重启吗？**：不需要！下一轮对话命中该技能时自动按文件修改时间热更新，终端会打印 `技能热加载`。
- **没有构建 Python 向量索引能跑吗？**：能跑。系统会自动降级为 SQLite FTS5 全文关键词检索，并在日志打印 `[warn] … 向量检索降级为关键词检索`。
- **想看行情子接口、日 K 缓存等更细的执行过程？**：使用 `LOG_LEVEL=debug make run` 打开调试级中文日志。
- **忘记填 `DEEPSEEK_API_KEY` 会白屏吗？**：不会。模型调用失败时会自动降级为基于本地知识库专题与原文的离线可读答复。

---

## 七、开源协议

本项目基于 [MIT License](LICENSE) 开源，欢迎学习、交流与基于本架构扩展自己的多大师知识库。
