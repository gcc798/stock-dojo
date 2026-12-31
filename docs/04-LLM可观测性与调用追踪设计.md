# 04 · LLM 可观测性与调用追踪设计

> 本文档为 `stock-dojo` LLM 调用全链路可观测系统的正式设计与执行清单，便于跨会话/多 Agent 接力维护。

## 1. 背景与目标

当前系统中有 4 处与 LLM 交互的场景：
1. **对话 Agent**（`scene = "chat"`）：多步 ReAct Function Calling 循环，含 Skill 路由、实盘持仓上下文注入、多工具并行调用与流式回答。
2. **大师重评**（`scene = "radar_ai"`）：实战看板知识库预检 + 单次结构化 JSON 批量定评（含 JSON 格式异常补发重试）。
3. **长会话摘要压缩**（`scene = "compact"`）：后台将滑出热窗口的历史轮次压缩为股票会话纪要。
4. **原文摘录**（`scene = "extract"`）：单次 LLM 提炼命中的大师原文要点。

此前这些调用对用户呈「黑盒」状态，无法系统化排查慢查询、高 Token 消耗、缓存失效或 Tool 漏调问题。本方案参考 **Langfuse** 与 **OpenTelemetry GenAI Semantic Conventions** 的两层模型（`Trace → Observation`），直接复用本地 **DuckDB** 实现零外部依赖的观测台。

---

## 2. 核心设计决策

- **两层数据模型**：`llm_traces`（一次提问 / 一次重评 / 一次压缩）+ `llm_observations`（该次执行内部的 `context` / `llm` / `tool` / `knowledge` 步骤节点）。
- **会话级聚合浏览**：对话 Agent Tab 按 `chat_id` 聚合成会话列表，点击会话后展开该会话下的**连续多轮对话**，点击任意一轮查看完整的 Waterfall 时间轴与每步 Prompt / Reasoning / Tool / Response。
- **零阻塞异步落库**：Trace 写入通过后台协程旁路落入 DuckDB，不增加流式响应延迟，落库失败仅记录 `slog.Warn` 而不影响业务。
- **纯手动清理（无自动过期删除）**：DuckDB 不自动删除历史 Trace，提供前端「手动清理」入口（支持按天数清理如 7 天前 / 30 天前，或清空指定场景/全部数据，需二次确认）。
- **人工复盘闭环**：每条 Trace 支持 `👍 / 👎` 评分与文字备忘（`review_note`），便于筛选差评样本进行 Prompt / Skill 调优。
- **安全与体积保护**：
  - 严禁记录任何 `APIKey` 或鉴权头；
  - 单条 Observation 的 `input_text` / `output_text` 超过 `64 KiB`（65536 字节）时自动截断并标记 `truncated = true`。

---

## 3. DuckDB 表结构（无物理外键 / 无 CHECK）

存储位置：复用现有 `data/market_ts.duckdb`（`internal/tsstore/llm_trace.go`）。

### 3.1 `llm_traces`（顶层追踪表）

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `trace_id` | VARCHAR | 唯一追踪 ID |
| `req_id` | VARCHAR | 关联 HTTP 请求 ID（对应日志文件 `req_id`） |
| `scene` | VARCHAR | `chat` / `radar_ai` / `compact` / `extract` |
| `master_id` | VARCHAR | 大师 ID（如 `laiquyouxin`） |
| `chat_id` | VARCHAR | 关联会话 ID（仅 `chat` / `compact` / `extract` 有值） |
| `chat_title` | VARCHAR | 会话标题或看板批次标题 |
| `stock_code` | VARCHAR | 关联 6 位标的（可选） |
| `stock_name` | VARCHAR | 关联标的名称（可选） |
| `source_scene` | VARCHAR | 触发来源（如 `radar_card` / `direct` / `auto_refresh`） |
| `provider` | VARCHAR | `deepseek` / `ollama` |
| `model` | VARCHAR | 模型名称 |
| `thinking` | BOOLEAN | 是否开启思考模式 |
| `skills_json` | VARCHAR | 命中 Skill ID 数组 JSON |
| `tools_json` | VARCHAR | 实际调用 Tool 名称数组 JSON |
| `llm_step_cnt` | INTEGER | LLM 推理步数 |
| `tool_call_cnt` | INTEGER | Tool 调用总次数 |
| `ttft_ms` | BIGINT | 首字延迟（毫秒，非流式为 0） |
| `total_ms` | BIGINT | 总耗时（毫秒） |
| `cache_hit_tokens` | INTEGER | 前缀缓存命中输入 Token |
| `cache_miss_tokens` | INTEGER | 未命中缓存输入 Token |
| `output_tokens` | INTEGER | 输出 Token |
| `total_tokens` | INTEGER | 总 Token（三者之和） |
| `est_cost_rmb` | DOUBLE | 估算费用（人民币元） |
| `status` | VARCHAR | `ok` / `fallback` / `error` |
| `error_msg` | VARCHAR | 失败或降级原因 |
| `input_preview` | VARCHAR | 输入摘要（前 200 字符） |
| `output_preview` | VARCHAR | 输出摘要（前 240 字符） |
| `rating` | INTEGER | 人工复盘打分：`1`(👍) / `0`(未评) / `-1`(👎) |
| `review_note` | VARCHAR | 人工复盘调优备忘 |
| `started_at` | VARCHAR | 开始时间（`YYYY-MM-DD HH:MM:SS`，Asia/Shanghai） |
| `created_ns` | BIGINT | 纳秒时间戳（排序与范围过滤基准） |

### 3.2 `llm_observations`（步骤明细表）

| 字段 | 类型 | 说明 |
| :--- | :--- | :--- |
| `obs_id` | VARCHAR | 步骤节点唯一 ID |
| `trace_id` | VARCHAR | 逻辑关联 `llm_traces.trace_id` |
| `seq` | INTEGER | 节点序号（从 1 递增） |
| `kind` | VARCHAR | `context` / `knowledge` / `llm` / `tool` |
| `name` | VARCHAR | 节点名称（如 `LLM Step 1`、`get_my_portfolio`、`实盘与技能上下文`） |
| `model` | VARCHAR | 模型名（仅 `llm` 节点） |
| `thinking` | BOOLEAN | 是否开启思考（仅 `llm` 节点） |
| `started_offset_ms` | BIGINT | 相对 Trace 开始时间的偏移毫秒数（绘制瀑布图） |
| `duration_ms` | BIGINT | 本步耗时（毫秒） |
| `ttft_ms` | BIGINT | 本步首字延迟（毫秒） |
| `cache_hit_tokens` | INTEGER | 本步缓存命中 Token |
| `cache_miss_tokens` | INTEGER | 本步未命中 Token |
| `output_tokens` | INTEGER | 本步输出 Token |
| `finish_reason` | VARCHAR | `stop` / `tool_calls` / `length` 等 |
| `status` | VARCHAR | `ok` / `error` |
| `error_msg` | VARCHAR | 错误详情 |
| `input_text` | VARCHAR | 完整输入（Prompt/Messages JSON、Tool 入参 JSON 等） |
| `reasoning_text` | VARCHAR | 模型思考链（`reasoning_content`） |
| `output_text` | VARCHAR | 完整输出（模型原始回复、Tool 返回结果、上下文正文等） |
| `truncated` | BOOLEAN | 是否因超过 64KiB 发生截断 |

### 3.3 DeepSeek 费用估算口径（参考值）
- `provider == "ollama"`：本地推理费用为 `0`。
- `provider == "deepseek"`：按 DeepSeek API 公开阶梯估算（缓存命中 `0.2 元 / 百万 Token`，缓存未命中 `2.0 元 / 百万 Token`，输出 `3.0 元 / 百万 Token`），用于横向对比与趋势分析。

---

## 4. API 接口设计（`trace_api.go`）

| 方法与路径 | 用途 |
| :--- | :--- |
| `GET /api/traces/stats?days=7&master=` | 顶部 KPI 汇总（总次数、成功率、总 Token、缓存命中率、估算费用、平均 TTFT / 总耗时、各场景计数） |
| `GET /api/traces/sessions?days=30&master=&status=&rating=&q=` | 对话 Agent 按 `chat_id` 聚合的会话列表（轮次数、累计 Token/费用、异常数、技能/工具集合、最近时间） |
| `GET /api/traces?scene=&chat_id=&days=&status=&rating=&q=&limit=` | 查询指定场景或指定会话下的 Trace 列表（支持 `scene=aux` 合并查询 `compact` + `extract`） |
| `GET /api/traces/:id` | 获取单条 Trace 及按 `seq` 排序的全部 Observations 明细 |
| `PUT /api/traces/:id/feedback` | 保存人工复盘评分与备忘（`{"rating": 1|0|-1, "note": "..."}`） |
| `DELETE /api/traces` | 手动清理历史记录（`{"older_than_days": 30, "scene": ""}`；`older_than_days=0` 表示清空匹配范围全部数据） |

---

## 5. 前端 UI 交互设计（`web/Observability.tsx`）

1. **侧边栏入口**：在「长期记忆」正下方新增 **「AI 观测」** 导航按钮，显示今日调用数与异常提示标。
2. **顶部控制与 KPI 条**：
   - 时间范围切换：`今日` / `近 7 天` / `近 30 天` / `全部`；
   - 状态筛选（全部 / 仅看异常降级 / 仅看 👎 差评）+ 搜索框；
   - 右上角「手动清理」按钮（弹窗选择清理 `30 天前` / `7 天前` / `当前 Tab 全部` / `清空全部`，二次确认后执行）。
   - 5 张紧凑 KPI 卡片：总调用与成功率、Token 与估算费用（¥）、前缀缓存命中率、平均 TTFT / 总耗时、工具调用频次。
3. **三 Tab 视图**：
   - **对话 Agent**：左侧按「会话」分组展示（标题、标的、轮次数、Token/费用、错误数）；点击会话展开/进入该会话的**连续多轮对话列表**；点击任意一轮，右侧显示完整详情。
   - **大师重评**：左侧按时间倒序展示每次大师重评记录（时间、周期、候选数、缓存命中率、Token/费用、耗时、状态）；点击右侧显示详情。
   - **后台辅助**：左侧展示 `长会话压缩` 与 `原文摘录` 记录；点击右侧显示详情。
4. **右侧详情检视区（Langfuse 风格）**：
   - Trace 头部元信息（模型、Token 拆解、缓存命中率、费用、耗时、命中 Skill & Tool 徽章、跳转到对应对话链接）。
   - **复盘标注条**：👍 / 👎 切换按钮 + 一句话调优备忘输入框 + 自动/点击保存。
   - **Waterfall 时间轴**：按 `started_offset_ms` 与 `duration_ms` 比例渲染每步进度条（区分 `context` / `knowledge` / `llm` / `tool` 颜色）。
   - **步骤黑盒内容检视器**：点击任意节点切换查看完整 `Input / Prompt`、`Reasoning 思考链`、`Output / Response`（含一键复制与换行格式化）。

---

## 6. 实施清单与进度（供接力追踪）

- [x] **Step 1**：输出本设计文档至 `docs/04-LLM可观测性与调用追踪设计.md`
- [x] **Step 2**：实现 DuckDB `llm_traces` / `llm_observations` 表与读写/聚合/清理接口（`schema.go`、`llm_trace.go`、`llm_trace_read.go`、`llm_trace_maintenance.go`）
- [x] **Step 3**：全链路埋点接入：
  - `internal/retrieval/stream_tools.go` 和 `internal/retrieval/inference_json.go` 解析单步用量与原始响应内容
  - `internal/agent/trace.go` & `internal/agent/runtime.go` & `chat.go`：记录完整 Agent Trace & Observations 并异步落库
  - `internal/radar/service.go`：记录大师重评 `radar_ai` Trace & Observations 并异步落库
  - `internal/agent/memory.go` 与 `search_api.go` 记录 `compact` 与 `extract` Trace 并异步落库
- [x] **Step 4**：新增 `trace_api.go` 并在 `server.go` / `main.go` 注册路由与注入 `TSStore`
- [x] **Step 5**：实现前端 `web/Observability.tsx`、侧边栏入口 `web/main.tsx` 及样式 `web/style.css`
- [x] **Step 6**：运行 `gofmt`、`go test -tags sqlite_fts5 -race ./...`、`go vet`、`make build`、`git diff --check`，并更新本文档完成状态
