# 股道研习室（`stock-dojo`）

面向 A 股的多大师私域知识库、盘中实战看板与策略后验验证 Agent 平台。采用 **Go 单二进制（内嵌 React 19 前端）+ SQLite + DuckDB** 架构，零外部中间件即可本机或轻量服务器运行。

> **声明**：本项目为个人学习整理与开源工程实践，非任何机构或个人官方出品；行情与分析结果仅供学习交流，不构成任何投资建议。

---

## 核心能力

- **数据与时间底座（一等公民）**：严格区分上游源时间（`AsOf`）与本地接收时间（`ReceivedAt`），绑定权威交易日与交易时段，覆盖沪深主板、创业板、科创板、北交所全市场实时报价、五档盘口、1m/5m 分时与前复权日/周/月 K；配置扶摇时由扶摇主供，纯免费链路与缺项由通达信 TCP、腾讯、新浪、巨潮+沪深交易所、财联社与 Yahoo Finance 补齐，外围与快讯优先金十 MCP。
- **多大师知识库与对话 Agent（SSE 流式）**：按 `masters/<id>/` 隔离各流派思想总纲、专题与全文/语义混合检索（SQLite FTS5 + 可选本机 Jina 向量），支持磁盘 `skills/*/SKILL.md` 热更新、热窗口滚动摘要压缩、跨会话长期记忆及「换位大师看这轮」。
- **实战看板、三日票池与飞书推送**：后台统一采集与大师重评，支持三日动态留存池（默认沪深主板、排除 ST），精选信号经 SQLite 事务队列幂等送达飞书私聊。
- **策略验证闭环与持仓风控**：选股解释区分 `WhySelected / WhyNow` 与 `observed / inferred`，重评经交易时段与数据质量护栏校验并沉淀至 DuckDB，盘后自动执行 `T+1 / T+3 / T+5` 后验对账；持仓账本支持单票/单板块集中度风险旗标，并对缺失数据诚实降级。
- **原生 LLM 可观测性**：DuckDB 记录两层 `Trace → Observation`（TTFT、前缀缓存命中、费用估算与人工复盘评分），配合按 `[r-0001]` 串联的中文结构化日志。

---

## 快速启动

### 1. 环境要求

- **Go** `1.27.4`（需 CGO 与 C 编译器，用于 SQLite FTS5 与 DuckDB）
- **Node.js** `20+`（构建嵌入式前端 `web/dist`）
- **Python** `3.12+`（可选，仅在构建语料审计与本机 Jina 向量索引时需要；不建向量默认走 FTS5 启动）

### 2. 安装、配置与运行

```sh
make deps
cp -n .env.example .env && chmod 600 .env
# 编辑 .env，填入 DEEPSEEK_API_KEY（或设置 INFERENCE_PROVIDER=ollama 使用本机模型）
make run
```

浏览器访问 `http://127.0.0.1:8787`。常用环境变量见 [.env.example](.env.example)，核心变量如下：

| 变量名 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `INFERENCE_PROVIDER` | `deepseek`（无 Key 回退 `ollama`） | 推理供应商：`deepseek` 或 `ollama` |
| `DEEPSEEK_API_KEY` / `DEEPSEEK_MODEL` | 无 / `deepseek-flash` | DeepSeek 密钥与模型 |
| `STOCK_DOJO_ADDR` | `127.0.0.1:8787` | 回环监听地址 |
| `STOCK_DOJO_PUBLIC_ORIGIN` / `STOCK_DOJO_ACCESS_PASSWORD` | 无 | 公网 HTTPS 反向代理来源与访问密码 |
| `STOCK_DOJO_CORPUS_DIR` / `STOCK_DOJO_PYTHON` | 自动发现 | 指定语料目录与本机 Jina Python 路径 |
| `FUYAO_API_KEY` / `JIN10_MCP_TOKEN` | 无 | 可选：扶摇主源与金十 MCP 凭据 |
| `RADAR_JOBS_CONFIG` | 无 | 可选：后台调度与飞书推送 YAML 配置路径 |
| `LOG_LEVEL` | `info` | 日志级别：`debug` / `info` / `warn` / `error` |

---

## 目录速览与文档导航

```text
├── main.go / bootstrap*.go / server_lifecycle.go     # 极薄启动入口、配置校验与优雅启停
├── internal/
│   ├── api/         # HTTP 路由、中间件、鉴权、SSE、对话流程与各资源 Handler
│   ├── agent/       # 单例 Runtime、ToolRegistry、SKILL.md 热加载与会话上下文
│   ├── llm/         # 大模型流式推理与 Tool Calling（DeepSeek / Ollama）
│   ├── market/      # 数据与时间一等公民底座、多源行情编排、情绪池与 ExternalEvidence
│   │   └── provider/ # 平级外部数据源适配器（fuyao/tdx/tencent/sina/cninfo/jin10/cls/yahoo）
│   ├── portfolio/   # 实盘账户资金、逐笔买卖流水、税费与 T+1 成本核算
│   ├── radar/       # 实战看板扫描、因子预筛、护栏、大师重评与后验对账引擎
│   ├── radarjobs/   # 盘中/盘后调度器、有界补录与飞书待发队列
│   ├── pools/       # 三日动态票池同步与查询
│   ├── knowledge/   # 多大师思想总纲、专题与知识库模型
│   ├── retrieval/   # FTS5 + Jina 混合检索与 RRF 排序
│   ├── store/       # SQLite 存储与 Goose 迁移
│   ├── tsstore/     # DuckDB 时序、决策信号、后验绩效与 LLM Trace
│   └── infra/       # 上海时间、限流并发池、独立熔断器、指标注册表与任务排空
├── masters/ / skills/ / web/ / docs/ / scripts/
```

完整架构设计、部署验收与开发约束请查阅 **[文档总索引](docs/README.md)** 与 **[开发约束](AGENTS.md)**：

- **数据架构层**：[共享行情与数据时间底座](docs/data/01-共享行情与数据时间底座.md) · [第三方数据能力](docs/data/02-第三方数据能力.md)
- **策略体系层**：[实战看板与飞书推送](docs/strategy/01-实战看板后台采集与飞书推送设计.md) · [策略体系与后验验证闭环](docs/strategy/02-策略体系与后验验证闭环设计.md)
- **Agent 实现层**：[Agent 架构](docs/agent/01-Agent架构与并发设计.md) · [Skill 与记忆](docs/agent/02-Skill加载与上下文记忆策略.md) · [知识库与检索](docs/agent/03-知识库与行情数据设计.md) · [LLM 可观测性](docs/agent/04-LLM可观测性与调用追踪设计.md)
- **工程与运维**：[后台开发约束](docs/engineering/01-后台开发约束.md) · [服务器部署与验收](docs/engineering/02-服务器部署与验收.md) · [开发难点与解决方案](docs/engineering/03-Agent开发难点与解决方案.md) · [Git 提交规范](docs/engineering/04-Git提交规范.md)

## 开源协议

基于 [MIT License](LICENSE) 开源。
