# 04 · Git 提交规范

本仓库采用 **Conventional Commits**（约定式提交）规范，确保提交历史清晰、可追溯、便于按模块检索与回滚。

## 提交格式

```text
<type>(<scope>): <subject>

[可选 body：说明改动背景、关键权衡或影响范围]

[可选 footer：如 Breaking Change 或关联问题]
```

- **type**（必填，小写英文）：标识本次提交的性质。
- **scope**（建议必填，小写英文）：标识本次改动的主要模块。
- **subject**（必填，中文为主）：用祈使语气简明概括改动目标，不超过 50 字，末尾不加句号。

## 允许的 type

| type | 说明 |
| --- | --- |
| `feat` | 新增功能或能力 |
| `fix` | 修复缺陷 |
| `refactor` | 代码重构（既不新增功能也不修复缺陷） |
| `perf` | 性能优化 |
| `docs` | 仅修改文档或注释 |
| `test` | 仅补充或调整测试 |
| `style` | 仅格式、样式微调（不影响逻辑） |
| `chore` | 构建脚本、依赖、配置等工程杂项 |

## 常用 scope

| scope | 对应范围 |
| --- | --- |
| `agent` | `internal/agent`、`skills/`、对话推理与工具循环 |
| `market` | `internal/market`、行情选源、交易日历、报价与分时 |
| `jin10` | `internal/jin10`、金十 MCP 采集与按需查询 |
| `radar` | `internal/radar`、`internal/radarjobs`、看板采集调度与飞书推送 |
| `pools` | `internal/pools`、三日票池同步与查询 |
| `store` | `internal/store`、`internal/tsstore`、SQLite / DuckDB 存储与迁移 |
| `web` | `web/` 前端页面、交互与样式 |
| `repo` | `AGENTS.md`、`README.md`、`docs/`、`Makefile` 等仓库级文档与配置 |

跨多个同层模块且无法归入单一 scope 时，可省略 scope（如 `chore: 更新依赖与构建脚本`）或按最核心的变更归属填写。

## 提交约束

1. **原子提交**：一次提交只做一件独立的事，不把无关的功能开发、重构与文档混在同一个 commit 中。
2. **禁止提交敏感信息与临时文件**：`.env`、密钥/Token、生产数据、`.agents.work/` 临时产物不得入库。
3. **提交前验证**：代码改动提交前应按 `AGENTS.md` 完成对应范围的构建、测试和 `git diff --check`。

## 示例

```text
feat(web): 用户消息支持右下角复制与原地编辑重发
fix(agent): 修复终态步 DSML 标记泄漏并增加无进展收口
feat(market): 引入统一交易日历并校准非交易日行情日期
docs(repo): 新增 Git 提交规范文档
```
