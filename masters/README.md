# 大师配置目录（`masters/`）

本目录采用**按目录隔离的多大师架构**：每位投资/交易大师拥有独立子目录，逻辑知识库按 `master_id` 严格隔离，而股票静态码表、历史日 K 缓存、跨会话长期记忆与 Agent 运行时底座全局共享。

## 如何 2 分钟接入一位新大师？

假设你要接入第二位大师（例如 ID 为 `trend_master`，显示名「趋势大师」）：

### 1. 创建大师目录与配置

```text
masters/trend_master/
├── master.json    # 必填：大师基础元数据（id / name / tagline / sort_order）
├── mind.json      # 必填：第一人称身份、说话风格、核心思想框架与风控底线
└── topics.json    # 可选：该大师的专题知识地图（供前端「思想体系」展示）
```

`master.json` 示例：

```json
{
  "id": "trend_master",
  "name": "趋势大师",
  "tagline": "中线趋势、均线结构与基本面共振",
  "default": false,
  "sort_order": 2
}
```

### 2. 导入该大师的知识素材（文章 / 复盘 / 笔记 / 逐字稿）

```sh
python3 -B scripts/ingest_knowledge.py \
  --master trend_master \
  --input <该大师的Markdown或TXT目录> \
  --type article \
  --tags 趋势,波段
```

### 3. 重建向量索引（可选）并重启服务

```sh
make index   # 若未建向量索引，系统也会自动走按 master_id 隔离的 SQLite FTS5 全文检索
make run
```

重启后，前端顶部栏的**大师切换器**会自动出现新大师，且每条回复旁会自动激活 **「换位大师看这轮」**，支持一键携带问题与客观盘面背景请另一位大师独立分析。
