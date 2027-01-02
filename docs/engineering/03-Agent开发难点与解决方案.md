# Agent 开发难点与解决方案

本文档持续记录股道研习室在 Agent 架构、模型协议、工具循环、行情与时间口径、外部数据源集成等开发排障过程中遇到的**核心难点、根因定位与工程解法**，供后续迭代查阅与防回归。

> **持续维护约定**：每当解决一个新的典型工程难点、模型协议坑、数据口径问题或非显然架构权衡时，应按文末模板在本文件末尾追加一条记录，并附上关键代码与回归测试位置。避免只记录现象或流水账，必须写清**根因**与**防复发约束**。

---

## 1. 工具循环到达上限时 DeepSeek 泄漏 `<｜DSML｜calls>` 并提前终止

### 现象
- 用户提问涉及多源取证（如看板 + 金十快讯 + 日历 + 主题搜索）时，前端正文突然输出原始标记 `< | | DSML | | calls>< | | DSML | | invoke name="get_external_market">...`，随后对话直接终止并落库。

### 根因
1. **步数护栏过紧**：原 `DefaultMaxSteps = 4` 实际只给 3 次工具调用机会，稍有换词重搜或 `load_skill` 就会撞上限。
2. **终态收口协议错误**：到达最后一步时，代码直接把 `tools` 从请求体中删除，且未提示模型停止调工具。前几步上下文中已有大量 `tool_calls` 与 `role: tool` 历史，DeepSeek 模型仍凭惯性尝试调工具；但在请求不带 `tools` 时，服务端退出工具解析态，将底层 DSML 原始标记当成普通 `delta.content` 吐出。
3. **误判终态**：由于结构化 `ToolCalls` 为空，运行时误认为模型已给出最终答案，直接发送 `EventDone` 结束。

### 解决方案
1. **协议层正确收口**：新增 `StreamToolStepWithChoice`，终态步**保留 `tools` 定义并显式传 `tool_choice: "none"`**，同时在不破坏消息角色交替的前提下，在末条 `tool` 回执末尾注入系统收口提示。
2. **流式防泄漏拦截 + 兜底补发**：在 `readDeepSeekToolStream` 中引入 `dsmlStreamFilter`（跨分片识别 `<｜DSML｜` / `< | | DSML`，不误伤 `< 3%` 等正常比较符），阻止脏标签流向前端；若检测到泄漏且前面仅输出短过渡语，自动补发一次 `tool_choice: "none"` 的收口请求。
3. **按场景动态步数 + 软收敛 + 无进展熔断**：
   - 纯知识库/战法问答 `DefaultMaxSteps = 10`，激活行情/外部取证技能或动态解锁行情工具自动放宽至 `MarketMaxSteps = 20`；
   - 中段及剩余最后 1 次工具机会时注入轻量软提醒；
   - 连续 2 步全部无进展（报错、窗口内重复调用或空搜索）时提前触发终态收口，避免 20 步护栏引发长耗时或烧光外部额度。

### 关键文件与回归测试
- 实现：[stream_tools.go](../../internal/retrieval/stream_tools.go)、[runtime.go](../../internal/agent/runtime.go)
- 测试：[inference_contract_test.go](../../internal/retrieval/inference_contract_test.go)（`TestCloudToolStreamChoiceNoneAndDSMLFilter`）、[agent_test.go](../../internal/agent/agent_test.go)（`TestRuntimeEnforcesMaxStepsGuardrail`、`TestRuntimeDynamicMaxSteps`、`TestRuntimeRecoversFromDSMLLeak`、`TestRuntimeNoProgressEarlyFinalize`）

---

## 2. 工具重复调用熔断如何兼顾实时性与缓存窗口

### 现象与难点
- 模型在多步推理中容易原地打转（反复用相同参数查同一资料），但如果一刀切禁止“同参数重复调用”，又会误伤高频实时数据或写操作工具。

### 根因
- 不同工具的数据新鲜度与幂等语义完全不同，不能用单一布尔开关控制去重。

### 解决方案
按工具的数据实时性与底层缓存口径分层定义 `toolDedupWindow`（并在 `RunState` 内按单轮维度记录，跨轮不锁死）：
- **静态 / 已发布快照类**（`search_knowledge`、`list_knowledge_topics`、`load_skill`、`get_radar_snapshot`、`get_three_day_pool`、`get_my_portfolio`、`resolve_stock`）：整轮内同参去重（JSON 规范化键屏蔽键序与空白差异）。
- **固定 TTL 准实时类**：`get_stock_quote`、`fetch_stock_snapshot`、`get_external_market(get_quote)` 使用 **15 秒**窗口；金十快讯/资讯/日历使用 **90 秒**窗口（与底层缓存 TTL 严格对齐）。
- **写操作或未声明缓存的高频实时工具**（如 `save_user_memory`）：窗口为 `0`，不做参数去重。
- 命中去重窗口时短路返回提示并标记 `NoProgress: true`，配合连续无进展熔断防止空转。

### 关键文件与回归测试
- 实现：[tool_executor.go](../../internal/agent/tool_executor.go)、[types.go](../../internal/agent/types.go)
- 测试：[tool_executor_test.go](../../internal/agent/tool_executor_test.go)（`TestToolDedupRespectsRealtimeAndCachePolicy`）

---

## 3. 外部搜索工具因多关键词拼接导致空结果与步数浪费

### 现象
- 模型调用 `get_external_market(mode="search_flash")` 时传入 `"原油 黄金 避险 油价"` 等空格拼接词，金十返回空列表，导致模型连续多步换词试错。

### 根因
- 金十搜索按单个关键词匹配，工具参数描述与空结果返回值缺乏明确的可行动纠错指引。

### 解决方案
1. 在工具 Schema（`tool_get_external_market.go`）与技能文档（`skills/market-evidence/SKILL.md`）中明确：每次只传**单个简短关键词**，多主题在同一轮并行发起多次调用。
2. 当 `search_flash`/`search_news` 返回空列表时，工具主动返回可行动的纠错提示（检测含空格时直接指出勿空格拼接多词），并置 `NoProgress: true` 供无进展熔断感知。

### 关键文件
- [tool_get_external_market.go](../../internal/agent/tool_get_external_market.go)、[market-evidence/SKILL.md](../../skills/market-evidence/SKILL.md)

---

## 4. 全链路时间与交易日历混乱（休市日被误标为当日盘后与“今日盈亏”）

### 现象
- 在周六（如 `2027-01-02 11:03`）提问时，Agent 用“今天已收盘”“今日情绪发酵”“今日盈亏 +304 元”等措辞描述实际上属于 `2026-12-31` 收盘的 A 股数据；看板快照标着 `交易日 2027-01-02 · 盘后收盘`，个股报价 `trade_date` 也是 `2027-01-02`，而三日票池 `latest_trade_date` 却是 `2026-12-31`，系统内部数据互相打架。

### 根因（5 处串联污染）
1. **源头误用**：同花顺扶摇 `/prices/snapshot` 顶层 `data.Timestamp` 是**服务端响应时刻**而非标的最后成交交易日，周末/节假日返回 12 月 31 日收盘价但带当日时间戳，代码直接将其当作 `TradeDate`。
2. **时段粒度过粗**：`SessionState(now)` 将周末和工作日盘前全标为 `"盘后收盘"`，且无法识别法定节假日（节假日盘中时段甚至会误判为 `"盘中实时"`）。
3. **看板直接采信假交易日**：`collectObjective` 以自然日初始化并用上述未校准的 `wave1Data.tradeDate` 覆盖。
4. **持仓上下文硬编码自然日**：`chat_portfolio.go` 与 `tool_get_my_portfolio.go` 无条件将涨跌盈亏标为 `今日盈亏`。
5. **系统提示词缺少权威时钟锚点**：`buildAgentSystemPrompt` 未注入当前北京时间、是否交易日及最近有效交易日，模型只能靠工具字段猜测。

### 解决方案
建立单一权威市场时钟真源，全链路严格分离四个时间概念：**当前北京时间 (`Now`)**、**市场阶段 (`MarketPhase`)**、**数据归属交易日 (`DataTradeDate`)**、**采集时间 (`CapturedAt`)**：
1. **统一市场时钟与交易日历**（`internal/market/calendar.go`）：
   - `MarketClock` 精确区分 `非交易日休市 / 盘前未开市 / 集合竞价 / 盘中实时 / 午间休市 / 盘后收盘`；
   - `NormalizeTradeDate` 强制将非交易日或盘前超前日期校准回 `LatestTradingDay`；
   - **关键边界**：仅当日历最大日期 `>= today`（如扶摇官方交易所日历）时才用日历权威判定法定节假日；若仅拿到历史已收盘日 K 备源（最大日期 `< today`），今日按工作日兜底避免盘中误判休市，休市/盘前仍优先取历史最新交易日以跳过节假日。
2. **行情与看板校准**：扶摇指数/个股快照、`PoolStock.LiveQuote()`、`FetchSnapshot` 与 `collectObjective` 均通过 `MarketClock` 校准 `TradeDate` 与 `SessionState`。
3. **持仓与工具去“伪今日”化**：休市日/盘前自动改为 `最近交易日(YYYY-MM-DD)收盘盈亏`；`get_radar_snapshot` 兼容历史已入库旧快照，若发现旧快照错标非交易日则自动校准并输出时间校准提示。
4. **系统提示词硬注入时间头**：每轮在系统提示词顶部注入权威时间、市场状态、数据归属交易日与下一交易日，并立下严格区分盘面交易日与外部快讯时间的铁律。

### 关键文件与回归测试
- 实现：[calendar.go](../../internal/market/calendar.go)、[fuyao_quotes.go](../../internal/market/fuyao_quotes.go)、[quotes.go](../../internal/market/quotes.go)、[snapshot.go](../../internal/market/snapshot.go)、[collect.go](../../internal/radar/collect.go)、[chat_portfolio.go](../../chat_portfolio.go)、[tool_get_my_portfolio.go](../../internal/agent/tool_get_my_portfolio.go)、[tool_get_radar_snapshot.go](../../internal/agent/tool_get_radar_snapshot.go)、[runtime.go](../../internal/agent/runtime.go)、[chat.go](../../chat.go)
- 测试：[calendar_test.go](../../internal/market/calendar_test.go)、[portfolio_tools_test.go](../../internal/agent/portfolio_tools_test.go)

---

## 追加记录模板

```markdown
## N. <问题标题>

### 现象
- 用户侧或日志中观察到的具体异常。

### 根因
- 触发该问题的底层机制、协议约束或数据流缺陷。

### 解决方案
- 采用的工程方案、关键权衡及防复发护栏。

### 关键文件与回归测试
- 实现：[file.go](../../path/to/file.go)
- 测试：[file_test.go](../../path/to/file_test.go)（`TestName`）
```
