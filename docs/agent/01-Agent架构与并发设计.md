# 01 · Agent 架构与并发设计

> 适合目标：完整理解垂直领域 Agent 的核心引擎是如何设计与拆分的，以及高并发下如何保证多用户、多会话完全不串台。

---

## 1. 设计目标与核心抽象

整套 Agent 核心引擎集中在 [`internal/agent/`](../../internal/agent)，围绕 **清晰边界、完全可控、单二进制交付** 组织，核心由 4 个职责明确的机制构成：
- **意图与领域路由（Skill）**：按场景加载对应的分析规范与工具白名单；
- **标准工具协议（Tool JSON Schema）**：每个外部能力封装为无状态、可独立测试的原子工具；
- **自主决策循环（Runtime Loop）**：流式 Function Calling + 并发工具执行 + 步数护栏与降级兜底；
- **状态与记忆管理（Session & Memory）**：将多轮历史、滚动摘要与跨会话记忆同运行时彻底解耦。

---

## 2. 系统全景与请求生命周期

```mermaid
flowchart LR
    U["用户输入 + chat_id"] --> HTTP["chat_api.go（SSE / JSON 适配）"]
    HTTP --> CM["ContextManager (加载会话 + 滚动摘要压缩)"]
    HTTP --> MEM["Store.ListMemories (加载跨会话长期记忆)"]
    CM --> RT["Runtime (全局只读单例)"]
    MEM --> RT
    RT --> SR["SkillRegistry (元数据匹配 + 磁盘按需加载)"]
    SR -->|激活技能正文 + 工具白名单| LOOP["Multi-Step Tool Loop (最多 4 步)"]
    LOOP <-->|StreamToolStep| LLM["大模型 (DeepSeek / Ollama)"]
    LOOP <-->|并发执行| TR["ToolRegistry (按本步白名单开放工具)"]
    TR --> ST["RunState (单轮并发安全状态)"]
    ST -->|EventStatus / EventMeta / EventDelta / EventDone| HTTP
    HTTP --> DB["SQLite (AppendTurn 自动持久化)"]
```

### 核心职责分层（严格解耦）

| 模块 | 文件 | 核心职责 |
| :--- | :--- | :--- |
| **启动装配** | [`main.go`](../../main.go)、[`server_lifecycle.go`](../../server_lifecycle.go) | 校验配置、构造依赖、绑定端口并管理服务启停 |
| **资产与日志** | [`bootstrap_knowledge.go`](../../bootstrap_knowledge.go)、[`bootstrap_logging.go`](../../bootstrap_logging.go) | 知识资产核验和中文 `log/slog` 配置 |
| **HTTP 路由** | [`server.go`](../../server.go)、[`history_api.go`](../../history_api.go)、[`memory_api.go`](../../memory_api.go)、[`catalog_api.go`](../../catalog_api.go) | 挂载安全中间件及会话、长期记忆、知识目录接口 |
| **对话入口** | [`chat_api.go`](../../chat_api.go)、[`chat.go`](../../chat.go) | HTTP 入口校验参数并输出 JSON 或 SSE。两种传输共用会话上下文、Agent 执行和回复持久化 |
| **Agent 协议与状态** | [`internal/agent/types.go`](../../internal/agent/types.go) | `Tool` 接口、`Skill` / `Request` / `Event`、单轮并发安全 `RunState` |
| **注册表** | [`internal/agent/registry.go`](../../internal/agent/registry.go) | `ToolRegistry`（工具查找与按白名单导出协议）与 `SkillRegistry`（路由与按需缓存） |
| **原子工具集** | [`tool_registration.go`](../../internal/agent/tool_registration.go) | 统一装配同包的 `tool_<工具名>.go` 实现 |
| **运行时引擎** | [`internal/agent/runtime.go`](../../internal/agent/runtime.go) | 核心循环：路由 Skill → 多步流式 Tool Calling → 并发执行工具 → 步数护栏 → 离线兜底 |

端口绑定成功后才启动后台任务。服务退出时先停止接收 HTTP 请求并排空在途处理，再停止调度和后台任务，最后关闭客户端及存储。

---

## 3. 核心设计取舍：为什么 `Runtime` 可以做成全局只读单例？

初学者最常见的疑问是：**“全局只有一个 `Runtime` 实例，多个用户同时发消息不会串台吗？”**

答案是**完全不会**，关键在于严格划分 **“只读代码设施”** 与 **“每轮可变业务数据”**：

```text
全局唯一（启动装配 1 次，运行期只读）          每次请求独立（并发 1000 个完全隔离）
┌───────────────────────────┐                ┌───────────────────────────────────┐
│ Runtime (全局单例 · 只读)  │ ◄─── 并发只读 ──┤ Goroutine A（用户A · 会话 chat_1）│
│  - Mind      (只读总纲)    │                │  - reqA（问题、摘要、Token回调A）  │
│  - Skills    (带锁缓存)    │                │  - stateA（本轮拉到的东财行情）     │
│  - Tools     (只读注册表)  │                │  - messagesA（栈上局部消息数组）    │
│  - Inference (只读配置)    │                └───────────────────────────────────┘
└───────────────────────────┘                ┌───────────────────────────────────┐
              ▲                              │ Goroutine B（用户B · 会话 chat_2）│
              └─────────────────── 并发只读 ──┤  - reqB（问题、摘要、Token回调B）  │
                                             │  - stateB（本轮拉到的宁王行情）     │
                                             │  - messagesB（栈上局部消息数组）    │
                                             └───────────────────────────────────┘
```

### 工程实现铁律（反例与正解）
- **反例（会导致并发串台）**：把本轮私有的 `Observe` Token 统计回调直接写进 `rt.Inference.Observe = ...`。两个并发请求同时进来会互相覆盖，产生 Data Race。
- **本项目的正解**：
  1. `Observe` 挂在每轮入参 `agent.Request.Observe` 中（[`types.go`](../../internal/agent/types.go)）。
  2. 在 `Runtime.Run()` 函数栈内按值拷贝一份局部配置：`inference := rt.Inference; inference.Observe = req.Observe`（[`runtime.go`](../../internal/agent/runtime.go)）。
  3. 底层共享基础设施均自带并发保护：
     - `MarketClient` 内存缓存使用 `sync.Mutex`；
     - `SkillRegistry` 磁盘正文缓存使用 `sync.RWMutex`；
     - SQLite `Store` 使用 `MaxOpenConns(1)` 串行写入；
     - 本地 Python 向量 `Encoder` 使用 `TryLock`，忙时优雅降级关键词检索。
- **并发验证**：[`agent_test.go`](../../internal/agent/agent_test.go) 中的 `TestRuntimeSingletonConcurrentRequestsDoNotCrossTalk` 使用 8 个并发 Goroutine 同时调用同一个单例 `Runtime`，并通过 `go test -tags sqlite_fts5 -race ./...` 验证零竞态、零串台。

---

## 4. 一次多步工具调用的真实执行流程

以用户问 **“宁王今天为什么跌？”** 为例：

1. **Skill 路由**：`SkillRegistry.Match` 命中 `stock-analysis`，从磁盘按需加载 `skills/stock-analysis/SKILL.md` 正文，并把授权工具白名单扩大为 `resolve_stock` + `fetch_stock_snapshot` + `search_knowledge`。
2. **Step 1（自主决策）**：DeepSeek 判断“宁王”不是 6 位代码，通过 Function Calling 发起 `resolve_stock(query="宁王", official_name="宁德时代", profile="全球动力电池龙头")`。
3. **工具执行与知识沉淀**：`ResolveStockTool` 先查本地 SQLite `stock_registry`；若未命中，经免费公开行情接口核验为 `300750`，把俗称别名 `"宁王"` 和静态画像永久写回本地（下次 0ms 本地命中，不再问模型）。
4. **Step 2（取证联动）**：拿到 `300750` 后，模型调用 `fetch_stock_snapshot(code="300750")` 拉取 5 维盘面快照（同时将历史已收盘日 K 缓存至 `stock_daily_cache`）；看到“电池板块弱势 / 放量回落”特征后，并发或接着调用 `search_knowledge` 检索对应的“来去由心”板块与权重分析逻辑。
5. **Step 3（流式终答）**：模型不再调工具，通过 `StreamToolStep` 实时推送 `EventDelta` 经 SSE 逐字流式输出第一人称回复，同时前端标题旁自动折叠展示「盘面快照」和「参考依据」。

### 双重安全护栏
- **防死循环护栏（`DefaultMaxSteps = 4`）**：到达最后一步时，Runtime 主动清空 `stepTools = nil`，强制模型汇总已有事实输出最终答复。
- **双模式兼容（DeepSeek vs 本地 Ollama）**：DeepSeek 模式走原生流式 Function Calling 循环；本地小模型（Ollama）模式在 `runWithDeterministicPlan` 中复用同一套 `ToolRegistry` 执行确定性工具取证，避免小模型 JSON 协议不稳定。
- **上游故障优雅降级**：若模型尚未吐出正文时网络报错，Runtime 自动执行 `fallbackAnswer` 基于本地知识库返回可读的离线兜底答复，绝不白屏报错。

---

## 5. 如何新增一个原子 Tool？

所有工具都实现 [`types.go`](../../internal/agent/types.go) 中的极简接口：

```go
type Tool interface {
    Name() string
    Description() string
    Parameters() map[string]any
    Execute(ctx context.Context, args json.RawMessage, state *RunState) (ToolResult, error)
}
```

只需两步即可扩展新能力（无需修改 `Runtime` 或 HTTP 路由）：
1. 在 `internal/agent/tool_<工具名>.go` 实现上述 4 个方法，并在 [工具注册入口](../../internal/agent/tool_registration.go) 装配；
2. 在 `RegisterDefaultTools` 中注册，并在对应 `skills/*/SKILL.md` 的 `tools:` 白名单里加上该工具名。
