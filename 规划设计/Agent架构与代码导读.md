# 零框架 Agent 架构与代码导读

本项目不依赖任何第三方 Agent 框架（如 LangChain / CrewAI），用纯 Go 实现了一套标准的 **垂直领域 Agent 范式**。全套核心代码集中在 `internal/agent/`（约 500 行），非常适合从零理解 Agent 的真实工作原理。

## 1. Agent 的五个核心部件

```mermaid
flowchart LR
    U[用户输入 + 历史会话] --> SR[SkillRegistry 技能路由]
    SR -->|激活领域指引 + 工具白名单| RT[Runtime Agent 循环]
    RT <-->|StreamToolStep Function Calling| LLM[大模型 DeepSeek / Ollama]
    RT <-->|并发执行| TR[ToolRegistry 工具注册表]
    TR --> T1[resolve_stock 码表+自学习]
    TR --> T2[fetch_stock_snapshot 实时/盘后行情]
    TR --> T3[search_knowledge 混合知识检索]
    TR --> T4[list_knowledge_topics 体系导航]
    TR -->|沉淀结构化事实| ST[RunState 运行态]
    ST -->|EventMeta / EventDelta / EventDone| HTTP[chat.go 薄适配层 SSE/JSON]
```

| 层次 | 对应文件 | 职责说明 |
| --- | --- | --- |
| **Core Types & State** | [types.go](../internal/agent/types.go) | 定义 `Tool` 接口、`Skill` 结构体、与传输协议解耦的 `Event` 事件，以及并发安全的 `RunState`（汇集本轮工具产出的参考依据、专题与盘面快照） |
| **Registry** | [registry.go](../internal/agent/registry.go) | `ToolRegistry` 统一管理原子工具、按白名单导出标准 JSON Schema 协议；`SkillRegistry` 根据用户意图动态激活对应技能 |
| **Tools（手脚）** | [tools.go](../internal/agent/tools.go) | 每个原子能力独立封装为一个实现了 `Tool` 接口的结构体，互不耦合，可在任何 Skill、HTTP 路由或 CLI 脚本中复用 |
| **Skills（专业剧本）** | [skills.go](../internal/agent/skills.go) | 将“该场景的思考规范 + 允许使用的工具白名单 + 触发条件”打包成独立技能，避免把所有规则塞进一个巨型 Prompt |
| **Runtime（大脑循环）** | [runtime.go](../internal/agent/runtime.go) | 核心 `while (step < MaxSteps)` 循环：模型决策调工具 → 并发执行工具 → 写回观察结果 → 直到模型不再调工具并直接流式输出最终答案 |
| **HTTP 适配层** | [chat.go](../chat.go) | 不含任何业务逻辑，只负责从 SQLite 读历史、把 Agent 事件转成 SSE/JSON、结束后自动把该轮对话持久化回 SQLite |

## 2. 一次典型多步工具调用长什么样？

以用户问 **“宁王今天为什么跌？”** 为例：

1. **Skill 路由**：`SkillRegistry.Match` 命中 `stock-analysis` 技能，将授权工具白名单扩大为 `resolve_stock` + `fetch_stock_snapshot` + `search_knowledge`，并注入个股四层归因规范。
2. **Step 1（自主决策）**：大模型判断“宁王”还没有 6 位代码，通过 Function Calling 发起 `resolve_stock(query="宁王", official_name="宁德时代", profile="全球动力电池龙头…")`。
3. **工具执行与记忆沉淀**：`ResolveStockTool` 先查本地 SQLite `stock_registry`；若未命中，则经公开行情接口核验真身 `300750`，并把别名 `"宁王"` 和静态画像永久落库（下次直接 0ms 本地命中，不再询问模型）。
4. **Step 2（并发取证）**：大模型拿到 `300750`，发起 `fetch_stock_snapshot(code="300750")` 拉取盘中实时/盘后 5 维盘面（历史已收盘日 K 自动缓存到 `stock_daily_cache`）；看到快照显示“电池板块 -2.42% 最弱、最高连板 4 板”后，再调用 `search_knowledge` 精准检索对应的板块分化与权重定位逻辑。
5. **Step 3（流式终答）**：模型掌握全部客观事实与知识依据后不再调工具，直接通过 SSE 逐字流式输出第一人称“来去由心”分析，顶部同步折叠展示「盘面快照」和「参考依据」。
6. **防失控护栏**：到达 `MaxSteps`（默认 4 步）时自动移除 `tools` 列表，强制模型收敛总结，绝不死循环。

## 3. 如何扩展新工具或新技能？

- **加一个新 Tool**（例如“查询今日龙虎榜全榜”或“读取每日复盘模板”）：在 [tools.go](../internal/agent/tools.go) 实现 `Name / Description / Parameters / Execute` 四个方法，并在 `RegisterDefaultTools` 注册即可。
- **加一个新 Skill**（例如“盘后复盘陪练”）：在 [skills.go](../internal/agent/skills.go) 追加一个 `Skill` 定义（指定 `Match`、`ToolNames` 和 `Instructions`），**完全不需要修改 Runtime 循环或 HTTP 路由代码**。
