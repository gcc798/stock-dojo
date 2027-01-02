# 02 · Skill 按需加载与上下文记忆压缩策略

> 适合目标：理解现代 Agent 两大核心工程命题——**“为什么 Skill 要放磁盘按需加载”**以及**“长对话记忆与上下文压缩怎么做才既不遗忘又省钱”**。

---

## 一、Skill 管理：磁盘 `SKILL.md` + 三层渐进式披露

### 1. 为什么不把 Skill 写死在 Go 代码里，也不每次全量塞进 Prompt？

| 方案 | 缺陷 | 本项目取舍 |
| :--- | :--- | :--- |
| 全部规则写死在一个巨型 System Prompt | Token 暴涨、不同场景指令互相打架、注意力被稀释 | **放弃** |
| Skill 写死在 Go 源码字符串里 | 改一句话提示词也要重新编译、重启服务，非程序员难维护 | **仅作单测兜底** |
| **磁盘 `skills/*/SKILL.md` + 渐进式按需加载** | 需要一个小解析器（~150 行纯 Go，零依赖） | **正式采用** |

### 2. 标准目录与文件结构

所有正式技能存放在根目录 [`skills/`](../../skills)：

```text
skills/
├── methodology-tutor/SKILL.md   # 炒股思想与战法研习（常驻）
├── market-deduction/SKILL.md    # 口述盘面与持仓推演（常驻）
└── stock-analysis/SKILL.md      # 实时与盘后个股涨跌归因（按需激活）
```

每个 `SKILL.md` 由 **YAML Frontmatter（元数据）+ Markdown 正文（领域 SOP）** 构成，例如 [`skills/stock-analysis/SKILL.md`](../../skills/stock-analysis/SKILL.md)：

```markdown
---
id: stock-analysis
name: 实时与盘后个股涨跌归因
description: 自动识别 A 股代码/俗称并沉淀到本地码表，拉取盘中实时或盘后多维盘面，并联动知识库拆解涨跌原因。
always_active: false
requires_market: true
match_stock_code: true
tools: resolve_stock, fetch_stock_snapshot, search_knowledge, save_user_memory
cues: 为什么涨, 为什么跌, 炸板, 东财, 宁王, ...
exclude_cues: 什么是, 是什么意思, 怎么用, ...
---

- 当用户提到具体 A 股代码、正式简称或俗称……
```

### 3. 三层渐进式加载与免编译热更新

实现见 [`internal/agent/skill_loader.go`](../../internal/agent/skill_loader.go) 与 [`internal/agent/registry.go`](../../internal/agent/registry.go)：

```mermaid
flowchart TD
    S0["服务启动：LoadSkillsDir(skills)"] --> L1["第 1 层 · 元数据索引<br/>仅解析 Frontmatter（id/name/description/tools/cues）<br/>不把正文常驻内存"]
    L1 --> M{"本轮提问命中技能？"}
    M -->|命中（如问 300059 为什么跌）| L2["第 2 层 · 按需加载正文<br/>Resolve() 按 mtime 缓存读取 Markdown 正文<br/>并授权对应 tools 白名单"]
    M -->|未命中| IDX["仅注入 1 行轻量目录索引<br/>（让模型知道还有这个技能存在）"]
    IDX -->|模型判断仍需要| L3["第 3 层 · 工具动态解锁<br/>模型自主调用 load_skill(skill_id)<br/>读取正文并在下一步解锁配套工具"]
```

- **免编译热更新**：`SkillRegistry` 按文件修改时间（`mtime`）缓存磁盘正文。你在编辑器里直接修改 `skills/stock-analysis/SKILL.md` 并保存，**下一轮提问会自动重新加载最新正文**，并在终端打印：
  ```text
  14:21:03.112 [信息] 技能热加载 | 技能=stock-analysis 文件=skills/stock-analysis/SKILL.md
  ```
- **新增技能**：只需在 `skills/<新技能名>/SKILL.md` 按上述 Frontmatter 格式新建文件并重启扫描即可（修改已有技能内容甚至无需重启）。

---

## 二、三层记忆体系设计

大模型 API 本身无状态。为了让“来去由心”越聊越懂你、长聊不失忆，项目将记忆明确拆成 3 层，全部持久化在本地 SQLite（知识索引重建不会清空它们）：

| 记忆层级 | 生命周期 | 数据库表 | 解决什么问题 |
| :--- | :--- | :--- | :--- |
| **1. 会话工作记忆**（热窗口 + 滚动摘要） | 单个会话内（跨重启保留） | `chat_sessions` + `chat_turns` | 保证最近几轮逐字精准连贯，同时把更早轮次压缩成纪要，防超长对话丢关键事实 |
| **2. 跨会话用户长期记忆** | 跨所有会话永久有效（可随时增删） | `user_memories` | 记住你的稳定画像（操作周期、能否盯盘、关注方向、风控纪律），新开会话自动生效 |
| **3. 领域实体静态缓存** | 全局永久有效（自动学习沉淀） | `stock_registry` + `stock_daily_cache` | 学过的股票代码、俗称别名（如“宁王→300750”）、行业概念与已收盘日 K 永久复用 |

---

## 三、上下文压缩策略的工程取舍

长对话场景下，直接把全部历史轮次塞进模型会导致两个问题：**Token 费用线性爆炸** + **注意力分散导致关键前提被稀释**。

行业里常见 3 种做法，我们的取舍对比如下：

| 策略 | 优点 | 缺点 | 取舍结论 |
| :--- | :--- | :--- | :--- |
| **方案 A：纯硬截断**（只留最近 6 轮） | 实现最简单 | 聊到第 7 轮，第 1 轮交代的“我 18.5 元半仓买了 300059、偏短线”直接丢失 | **弃用** |
| **方案 B：每聊 1 轮就重压一次摘要** | 上下文最紧凑 | 每次前缀都在变，**彻底破坏 DeepSeek Prompt Cache 命中率**，反而更慢更贵 | **弃用** |
| **方案 C：热窗口 + 惰性批次滚动摘要** | 兼顾细节保真、长期不遗忘与高缓存命中率 | 需管理摘要覆盖轮次与并发一致性 | **正式采用** |

### 具体实现机制（[`internal/agent/memory.go`](../../internal/agent/memory.go)）

```text
历史总轮次： [ 第1轮 ][ 第2轮 ][ 第3轮 ][ 第4轮 ] | [ 第5轮 ][ 第6轮 ][ 第7轮 ][ 第8轮 ]
            └────────── 滑出热窗口满 4 轮 ─────────┘   └──────── 热窗口（最近 4 轮原文） ────────┘
                              │
                              ▼（触发 1 次非思考轻量压缩，乐观锁落库 summary_until_turn=4）
发给模型的上下文：
  1. System Prompt（思想总纲 + 跨会话长期记忆 + 激活 Skill）   ← 长期稳定，命中 Prompt Cache
  2. 【本会话更早轮次的历史纪要】（锚定标的/持仓/周期/分水岭）  ← 多轮稳定，命中 Prompt Cache
  3. 最近 4~7 轮原始问答全文                                   ← 紧邻追问零失真
  4. 本轮用户提问
```

#### 四个关键工程细节：
1. **惰性批次阈值**：保留最近 `recentVerbatimTurns = 4` 轮原文；只有当滑出热窗口的未压缩老轮次攒满 `compactBatchTurns = 4` 轮（或累计字数 ≥ `6000` 字）时，才触发一次滚动压缩。这意味着连续 3～4 轮对话的前缀完全不变，持续命中 DeepSeek 缓存。
2. **股票领域强锚点压缩 Prompt**：压缩调用关闭思考模式（`allowThinking = false`，快速低成本），强制要求优先保留：
   - 讨论过的标的（名称 + 6 位代码）
   - 用户交代的持仓状态、成本价、仓位、操作周期与盯盘条件
   - 已达成共识的核心判断、强弱分水岭与未展开的追问方向
3. **乐观锁防并发覆盖**：更新摘要执行 `UPDATE chat_sessions SET summary=?, summary_until_turn=? WHERE id=? AND summary_until_turn=?`（[`internal/store/history.go`](../../internal/store/history.go)），即使同一会话出现并发请求，也不会用旧摘要覆盖新摘要。
4. **工具大观察不进历史 + 压缩失败不阻断**：
   - 历史回放只放用户提问与最终答复正文，不重复塞入历史轮次里动辄数千字的原始行情快照和知识片段；
   - 如果后台压缩因网络波动失败，仅打印 `[警告] 会话上下文压缩失败，沿用现有窗口`，不影响用户正常拿到本轮答复。

---

## 四、跨会话长期记忆的透明治理

为了避免“AI 偷偷记错用户信息形成黑盒”，长期记忆同时具备 **自动沉淀** 与 **人工全权管理** 两条通道：
- **对话自动沉淀**：当你明确说“记住我上班没法盯盘，偏波段低吸”时，模型可调用 `save_user_memory` 写入 `user_memories`，并在日志打印 `长期记忆落库`。
- **前端透明管理**：点击网页右上角「**记忆**」按钮（对应 `/api/memories` 的 `GET / POST / DELETE`），可随时查看所有已记住的条目、按分类（`交易风格 / 关注标的 / 风控纪律 / 个人画像`）手动新增或一键删除。
