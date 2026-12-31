package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
)

// 工具执行预算与本地别名长度约束常量。
const (
	stockSnapshotTimeout = 12 * time.Second // 单次多维盘面快照抓取的硬超时上限
	minStockAliasRunes   = 2                // 允许写入本地码表的最短俗称字符数
	maxStockAliasRunes   = 12               // 允许写入本地码表的最长俗称字符数
	maxMatchedTopics     = 3                // 单次知识检索最多关联的专题数量
)

// ToolDeps 汇总所有原子工具共享的基础设施依赖，便于在不同入口或测试中统一装配。
type ToolDeps struct {
	Repo         knowledge.Repository      // 本地知识库只读检索仓库
	Registry     market.RegistryStore      // 本地股票码表与历史日 K 缓存仓库
	Watchlist    market.WatchlistStore     // 用户自选与持仓观察列表存储（可选）
	Portfolio    market.PortfolioStore     // 用户账户总资金与逐笔交易流水存储（可选）
	RadarStore   knowledge.RadarStore      // 实战看板历史快照存储（可选）
	Memory       knowledge.MemoryStore     // 跨会话用户长期记忆存储（可选）
	Skills       *SkillRegistry            // 领域技能注册表，供 load_skill 按需加载正文（可选）
	Masters      *knowledge.MasterRegistry // 多大师只读注册表（支持按当前大师严格隔离知识与专题）
	Encoder      *retrieval.Encoder        // 本机语义向量编码器
	MarketClient *market.Client            // 免费公开 A 股行情客户端
	Catalog      knowledge.Catalog         // 兼容单大师测试的教学卡片与补充要点目录
	Mind         knowledge.Mind            // 兼容单大师测试的作者思想总纲
	Topics       []knowledge.Topic         // 兼容单大师测试的跨来源专题知识目录
}

// RegisterDefaultTools 向注册表装配全套标准原子工具；未传入行情、记忆或技能依赖时自动省略对应工具。
func RegisterDefaultTools(reg *ToolRegistry, deps ToolDeps) {
	reg.Register(&SearchKnowledgeTool{
		repo:    deps.Repo,
		encoder: deps.Encoder,
		masters: deps.Masters,
		catalog: deps.Catalog,
		topics:  deps.Topics,
	})
	reg.Register(&ListTopicsTool{
		masters: deps.Masters,
		mind:    deps.Mind,
		topics:  deps.Topics,
	})
	if deps.MarketClient != nil && deps.Registry != nil {
		reg.Register(&ResolveStockTool{
			store:  deps.Registry,
			client: deps.MarketClient,
		})
		reg.Register(&FetchStockSnapshotTool{
			store:  deps.Registry,
			client: deps.MarketClient,
		})
	}
	if deps.Portfolio != nil || deps.Watchlist != nil {
		reg.Register(&PortfolioTool{
			portfolio: deps.Portfolio,
			watchlist: deps.Watchlist,
			client:    deps.MarketClient,
		})
	}
	if deps.RadarStore != nil {
		reg.Register(&RadarSnapshotTool{
			store: deps.RadarStore,
		})
	}
	if deps.Memory != nil {
		reg.Register(&SaveUserMemoryTool{
			store: deps.Memory,
		})
	}
	if deps.Skills != nil {
		reg.Register(&LoadSkillTool{
			skills: deps.Skills,
		})
	}
}

// ResolveStockTool 优先查本地 A 股码表；未命中时经免费行情接口核验，并将新代码、俗称别名和静态主营画像持久化到本地 SQLite。
type ResolveStockTool struct {
	store  market.RegistryStore // 本地股票码表持久化存储
	client *market.Client       // 公开 A 股列表核验客户端
}

// Name 返回标的识别工具的注册名称。
func (t *ResolveStockTool) Name() string { return "resolve_stock" }

// Description 返回供模型理解标的识别能力与调用时机的说明文本。
func (t *ResolveStockTool) Description() string {
	return "将用户提到的股票代码、正式简称或俗称（如东财、宁王）解析并核验为准确的 6 位 A 股代码，同时把新发现的别名与静态主营画像永久写入本地数据库供后续直接复用。"
}

// Parameters 返回标的识别工具的 JSON Schema 入参定义。
func (t *ResolveStockTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "用户原话中的 6 位股票代码、正式名称或俗称别名（例如 300059、东财、宁王）",
			},
			"official_name": map[string]any{
				"type":        "string",
				"description": "可选：当你知道该俗称对应的正式 A 股简称时填写（如“宁王”对应“宁德时代”），便于精准核验",
			},
			"profile": map[string]any{
				"type":        "string",
				"description": "可选：不超过 30 字的静态主营业务与核心题材属性（核验后将持久化到本地避免重复询问）",
			},
		},
		"required": []string{"query"},
	}
}

func reqIDOf(state *RunState) string {
	if state == nil {
		return ""
	}
	return state.RequestID
}

// Execute 优先查询本地持久化码表；未命中时经免费行情源核验真实 A 股代码，并将别名与静态画像落库复用。
func (t *ResolveStockTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Query        string `json:"query"`
		OfficialName string `json:"official_name"`
		Profile      string `json:"profile"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	official := strings.TrimSpace(args.OfficialName)
	profile := strings.TrimSpace(args.Profile)
	if query == "" && official == "" {
		return ToolResult{}, errors.New("query 不能为空")
	}
	reqID := reqIDOf(state)

	// 1：优先 0ms 查本地持久化码表（代码、正式名称、已学别名）。
	if code := market.ExtractCode(query); code != "" {
		if existing, err := t.store.GetStock(ctx, code); err == nil && existing.Name != "" {
			if profile != "" && existing.Profile == "" {
				existing.Profile = profile
				if saveErr := t.store.UpsertStock(ctx, existing); saveErr != nil {
					slog.Warn("回写股票静态画像失败", "req_id", reqID, "code", existing.Code, "error", saveErr)
				}
			}
			slog.Info("标的识别", "req_id", reqID, "source", "本地缓存", "query", query, "stock", fmt.Sprintf("%s(%s)", existing.Name, existing.Code))
			return ToolResult{Content: formatStockInfo(existing, "本地码表命中")}, nil
		}
	}
	for _, candidate := range []string{query, official} {
		if candidate == "" {
			continue
		}
		if existing, err := t.store.FindStockByNameOrAlias(ctx, candidate); err == nil && existing.Code != "" {
			if query != "" && query != existing.Name && utf8.RuneCountInString(query) <= maxStockAliasRunes {
				if aliasErr := t.store.AddStockAlias(ctx, existing.Code, query); aliasErr != nil {
					slog.Warn("追加股票别名失败", "req_id", reqID, "code", existing.Code, "alias", query, "error", aliasErr)
				}
			}
			if profile != "" && existing.Profile == "" {
				existing.Profile = profile
				if saveErr := t.store.UpsertStock(ctx, existing); saveErr != nil {
					slog.Warn("回写股票静态画像失败", "req_id", reqID, "code", existing.Code, "error", saveErr)
				}
			}
			slog.Info("标的识别", "req_id", reqID, "source", "本地缓存", "query", query, "stock", fmt.Sprintf("%s(%s)", existing.Name, existing.Code))
			return ToolResult{Content: formatStockInfo(existing, "本地码表命中")}, nil
		}
	}

	// 2：本地未命中时，必须经免费公开 A 股列表反查核验真实代码与正式名称。
	var verified *market.StockInfo
	for _, kw := range []string{official, query} {
		if kw == "" {
			continue
		}
		hits, err := t.client.SearchStock(ctx, kw)
		if err != nil || len(hits) == 0 {
			continue
		}
		for _, h := range hits {
			if h.Code == kw || (official != "" && h.Name == official) || h.Name == query {
				item := h
				verified = &item
				break
			}
		}
		if verified == nil {
			item := hits[0]
			verified = &item
		}
		break
	}
	if verified == nil {
		return ToolResult{Content: fmt.Sprintf("未在公开 A 股码表中核验到“%s”对应的真实标的，请提醒用户提供准确的 6 位股票代码或正式名称。", query)}, nil
	}

	// 3：核验通过后永久写回本地 SQLite（含俗称别名与静态画像）。
	aliasLen := utf8.RuneCountInString(query)
	if query != "" && query != verified.Name && query != verified.Code && aliasLen >= minStockAliasRunes && aliasLen <= maxStockAliasRunes {
		verified.Aliases = []string{query}
	}
	if profile != "" {
		verified.Profile = profile
	}
	if saveErr := t.store.UpsertStock(ctx, *verified); saveErr != nil {
		slog.Warn("股票码表落库失败", "req_id", reqID, "code", verified.Code, "error", saveErr)
	}
	slog.Info("标的识别", "req_id", reqID, "source", "远端核验并落库", "query", query, "stock", fmt.Sprintf("%s(%s)", verified.Name, verified.Code), "alias", strings.Join(verified.Aliases, ","))
	if saved, err := t.store.GetStock(ctx, verified.Code); err == nil {
		return ToolResult{Content: formatStockInfo(saved, "已核验并写入本地码表")}, nil
	}
	return ToolResult{Content: formatStockInfo(*verified, "已核验并写入本地码表")}, nil
}

func formatStockInfo(info market.StockInfo, source string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s：%s（%s.%s）", source, info.Name, info.Code, strings.ToUpper(info.Market))
	if info.Industry != "" {
		fmt.Fprintf(&b, " · 行业：%s", info.Industry)
	}
	if len(info.Concepts) > 0 {
		fmt.Fprintf(&b, " · 概念：%s", strings.Join(info.Concepts, "、"))
	}
	if info.Profile != "" {
		fmt.Fprintf(&b, " · 定位：%s", info.Profile)
	}
	return b.String()
}

// FetchStockSnapshotTool 拉取指定 6 位 A 股代码的盘中实时或盘后多维盘面快照，并缓存已收盘历史日 K 线。
type FetchStockSnapshotTool struct {
	store  market.RegistryStore // 本地股票码表与已收盘日 K 缓存
	client *market.Client       // 多维免费行情聚合客户端
}

// Name 返回盘面快照抓取工具的注册名称。
func (t *FetchStockSnapshotTool) Name() string { return "fetch_stock_snapshot" }

// Description 返回供模型理解多维盘面快照能力与调用时机的说明文本。
func (t *FetchStockSnapshotTool) Description() string {
	return "拉取指定 6 位 A 股代码的盘中实时或盘后多维盘面快照（个股实时价与分时节奏、近 20 日收盘 K 线、大盘指数、全市场涨停/炸板/跌停与最高连板情绪、所属概念板块强弱、近期龙虎榜与新闻公告），用于按四层大局观分析涨跌原因。"
}

// Parameters 返回盘面快照工具的 JSON Schema 入参定义。
func (t *FetchStockSnapshotTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"code": map[string]any{
				"type":        "string",
				"description": "6 位 A 股股票代码，例如 300059、300750",
			},
		},
		"required": []string{"code"},
	}
}

// Execute 在限定超时预算内聚合个股实时/盘后多维盘面快照，同步沉淀到运行态；行情源不可用时返回可读提示文本而非中断对话。
func (t *FetchStockSnapshotTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	code := market.ExtractCode(args.Code)
	if code == "" {
		return ToolResult{Content: fmt.Sprintf("无效的 6 位 A 股代码：%q，请先调用 resolve_stock 核验准确代码。", args.Code)}, nil
	}
	reqID := reqIDOf(state)

	info, err := t.store.GetStock(ctx, code)
	if err != nil || info.Name == "" {
		if hits, sErr := t.client.SearchStock(ctx, code); sErr == nil {
			for _, h := range hits {
				if h.Code == code {
					info = h
					if saveErr := t.store.UpsertStock(ctx, info); saveErr != nil {
						slog.Warn("补写股票基础码表失败", "req_id", reqID, "code", info.Code, "error", saveErr)
					}
					break
				}
			}
		}
		if info.Code == "" {
			info = market.StockInfo{Code: code, Market: market.MarketPrefix(code)}
		}
	}

	fetchCtx, cancel := context.WithTimeout(ctx, stockSnapshotTimeout)
	defer cancel()
	snap, err := t.client.FetchSnapshot(fetchCtx, info, t.store)
	if err != nil {
		slog.Warn("拉取盘面快照失败", "req_id", reqID, "code", code, "error", err)
		return ToolResult{Content: fmt.Sprintf("暂时未能拉取 %s 的实时行情数据（%v）。请坦诚告知用户当前行情源波动，基于已知框架引导对方补充盘面，切勿编造股价。", code, err)}, nil
	}
	if state != nil {
		state.AddMarket(snap)
	}
	slog.Info("行情快照",
		"req_id", reqID,
		"stock", fmt.Sprintf("%s(%s)", snap.Stock.Name, snap.Stock.Code),
		"session", snap.SessionState,
		"quote", fmt.Sprintf("%.2f(%+.2f%%)", snap.Quote.Price, snap.Quote.PctChg),
		"bars", len(snap.RecentBars),
		"sectors", len(snap.Sectors),
		"news", len(snap.News),
		"missing", strings.Join(snap.Missing, "、"),
	)
	return ToolResult{Content: market.FormatForPrompt(snap)}, nil
}

// SearchKnowledgeTool 在本机多来源知识库与当前大师专题库中执行按大师严格隔离的混合检索。
type SearchKnowledgeTool struct {
	repo    knowledge.Repository      // 本地知识片段检索仓库
	encoder *retrieval.Encoder        // 本机向量编码器（为空时降级全文检索）
	masters *knowledge.MasterRegistry // 多大师只读注册表（非空时按 state.MasterID 严格隔离检索）
	catalog knowledge.Catalog         // 单大师回退用教学卡片与补充要点
	topics  []knowledge.Topic         // 单大师回退用跨来源专题目录
}

// Name 返回知识库检索工具的注册名称。
func (t *SearchKnowledgeTool) Name() string { return "search_knowledge" }

// Description 返回供模型理解知识库检索能力的说明文本。
func (t *SearchKnowledgeTool) Description() string {
	return "在当前大师专属的本机知识库（全文 FTS5 + 语义向量混合检索）与专题目录中，检索与指定战法、交易概念、盘面现象相关的核心逻辑与原文参考依据。"
}

// Parameters 返回知识库检索工具的 JSON Schema 入参定义。
func (t *SearchKnowledgeTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "精炼的中文检索词或短句，包含核心战法、概念或盘面状态（如：炸板六原则 题材分化 后排修复）",
			},
		},
		"required": []string{"query"},
	}
}

// Execute 执行按大师严格隔离的跨来源混合检索并关联专题与核验要点，将可溯源原文写入运行态供前端折叠展示。
func (t *SearchKnowledgeTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" && state != nil {
		query = state.Question
	}
	if query == "" {
		return ToolResult{}, errors.New("query 不能为空")
	}

	prev := ""
	masterID := ""
	if state != nil {
		prev = state.Previous
		masterID = state.MasterID
	}
	topics := t.topics
	catalog := t.catalog
	if t.masters != nil {
		m := t.masters.Resolve(masterID)
		masterID = m.ID
		topics = m.Topics
		catalog = m.Catalog
	}
	matchedTopics := knowledge.MatchTopics(topics, query, maxMatchedTopics)
	card := knowledge.Match(catalog.Cards, query, prev)

	rows, notice, err := retrieval.SearchDiverseForMaster(ctx, t.repo, t.encoder, masterID, query)
	if err != nil {
		return ToolResult{}, err
	}
	kind := "lexical"
	if strings.Contains(notice, "混合检索") {
		kind = "hybrid"
	}

	bundle, err := retrieval.PrepareMentorBundle(ctx, t.repo, rows, matchedTopics, card, catalog.Supplements, query)
	if err != nil {
		return ToolResult{}, err
	}
	if state != nil {
		state.AddTopics(bundle.Topics)
		state.AddSources(bundle.Sources, kind)
		if card != nil && state.Card == nil {
			state.Card = card
		}
	}
	topicNames := make([]string, 0, len(bundle.Topics))
	for _, tp := range bundle.Topics {
		topicNames = append(topicNames, tp.Name)
	}
	modeLabel := "关键词检索"
	if kind == "hybrid" {
		modeLabel = "混合检索"
	}
	slog.Info("知识检索",
		"req_id", reqIDOf(state),
		"master", masterID,
		"mode", modeLabel,
		"query", query,
		"hits", len(bundle.Sources),
		"topics", strings.Join(topicNames, "、"),
	)

	var b strings.Builder
	if len(bundle.Topics) > 0 {
		b.WriteString("### 命中的核心专题脉络\n")
		for _, topic := range bundle.Topics {
			fmt.Fprintf(&b, "- **%s（%s）**：%s\n", topic.Name, topic.Category, topic.Summary)
			for _, rule := range topic.Rules {
				fmt.Fprintf(&b, "  - %s\n", rule)
			}
		}
	}
	if card != nil && len(card.Unknown) > 0 {
		fmt.Fprintf(&b, "\n### 需注意的边界\n- 知识库未给出固定数值或未涵盖的部分：%s\n", strings.Join(card.Unknown, "、"))
	}
	if len(bundle.Evidence) > 0 {
		b.WriteString("\n### 检索到的知识参考片段\n")
		for i, item := range bundle.Evidence {
			fmt.Fprintf(&b, "%d. 《%s》\n%s\n\n", i+1, item.Source.Title, item.Text)
		}
	} else {
		b.WriteString("未检索到直接匹配的知识库片段；若是询问未涵盖的虚构概念，请坦诚说明知识库里没有相关内容。")
	}
	return ToolResult{Content: b.String()}, nil
}

// ListTopicsTool 返回当前大师完整的核心思想框架和全部专题目录，适用于体系总览与新手入门规划。
type ListTopicsTool struct {
	masters *knowledge.MasterRegistry // 多大师只读注册表
	mind    knowledge.Mind            // 单大师回退用核心思想总纲
	topics  []knowledge.Topic         // 单大师回退用专题目录
}

// Name 返回知识体系导航工具的注册名称。
func (t *ListTopicsTool) Name() string { return "list_knowledge_topics" }

// Description 返回供模型理解体系目录查询能力的说明文本。
func (t *ListTopicsTool) Description() string {
	return "读取当前大师完整的核心炒股思想框架与全部已整理的专题目录，适合回答“你会什么”“从哪里开始学”“整套体系包含哪些战法”等全局导航问题。"
}

// Parameters 返回知识体系导航工具的空入参 JSON Schema 定义。
func (t *ListTopicsTool) Parameters() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

// Execute 返回当前大师的思想框架与全部专题目录，并将前若干专题写入运行态元数据。
func (t *ListTopicsTool) Execute(_ context.Context, _ json.RawMessage, state *RunState) (ToolResult, error) {
	mind := t.mind
	topics := t.topics
	if t.masters != nil {
		masterID := ""
		if state != nil {
			masterID = state.MasterID
		}
		m := t.masters.Resolve(masterID)
		mind = m.Mind
		topics = m.Topics
	}
	if state != nil && len(topics) > 0 {
		state.AddTopics(topics[:min(maxMatchedTopics, len(topics))])
	}
	var b strings.Builder
	b.WriteString("### 核心思想框架\n")
	for _, layer := range mind.Framework {
		fmt.Fprintf(&b, "- **%s**：%s\n", layer.Layer, layer.Summary)
	}
	b.WriteString("\n### 全部专题目录\n")
	for i, topic := range topics {
		fmt.Fprintf(&b, "%d. **%s**（%s）：%s\n", i+1, topic.Name, topic.Category, topic.Summary)
	}
	return ToolResult{Content: b.String()}, nil
}

// SaveUserMemoryTool 将用户明确表达的长期交易偏好、盯盘条件或自选关注方向沉淀到跨会话记忆库。
type SaveUserMemoryTool struct {
	store knowledge.MemoryStore // 跨会话用户长期记忆存储
}

// Name 返回长期记忆写入工具的注册名称。
func (t *SaveUserMemoryTool) Name() string { return "save_user_memory" }

// Description 返回供模型理解何时沉淀跨会话长期记忆的说明文本。
func (t *SaveUserMemoryTool) Description() string {
	return "当用户明确表达长期稳定的个人交易画像（如偏短线低吸/波段、能否全天盯盘、固定仓位风控纪律、长期关注板块或自选方向）时，保存为跨会话长期记忆。不要保存一次性闲聊或单日行情噪音。"
}

// Parameters 返回长期记忆写入工具的 JSON Schema 入参定义。
func (t *SaveUserMemoryTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"category": map[string]any{
				"type":        "string",
				"description": "记忆分类：style（交易风格）、watchlist（关注标的/方向）、discipline（风控纪律）、general（通用画像）",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "简洁明确的一句话长期记忆内容（不超过 120 字）",
			},
		},
		"required": []string{"content"},
	}
}

// Execute 将新识别的长期用户画像写入 SQLite，并返回确认结果供模型自然告知用户。
func (t *SaveUserMemoryTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Category string `json:"category"`
		Content  string `json:"content"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	saved, err := t.store.UpsertMemory(ctx, knowledge.MemoryItem{
		Category: args.Category,
		Content:  args.Content,
	})
	if err != nil {
		return ToolResult{}, err
	}
	slog.Info("长期记忆落库", "req_id", reqIDOf(state), "category", saved.Category, "content", saved.Content)
	return ToolResult{Content: fmt.Sprintf("已写入长期记忆（%s）：%s", saved.Category, saved.Content)}, nil
}

// LoadSkillTool 支持模型看到第 1 层轻量技能目录后，按需加载未预激活技能的完整 SKILL.md 指引并解锁其工具白名单。
type LoadSkillTool struct {
	skills *SkillRegistry // 领域技能注册表与按需正文加载器
}

// Name 返回技能按需加载工具的注册名称。
func (t *LoadSkillTool) Name() string { return "load_skill" }

// Description 返回供模型理解渐进式按需加载领域技能的说明文本。
func (t *LoadSkillTool) Description() string {
	return "按技能 ID 从本地技能目录按需加载尚未激活的领域技能完整操作指南，并自动解锁该技能所需的配套工具。"
}

// Parameters 返回技能按需加载工具的 JSON Schema 入参定义。
func (t *LoadSkillTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"skill_id": map[string]any{
				"type":        "string",
				"description": "技能目录中列出的 skill_id（例如 stock-analysis）",
			},
		},
		"required": []string{"skill_id"},
	}
}

// Execute 按技能 ID 加载磁盘 SKILL.md 完整正文，并将该技能授权的工具追加到本轮运行态的动态白名单中。
func (t *LoadSkillTool) Execute(_ context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		SkillID string `json:"skill_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	id := strings.TrimSpace(args.SkillID)
	skill, ok := t.skills.Get(id)
	if !ok {
		return ToolResult{Content: fmt.Sprintf("未找到编号为 %q 的领域技能。", id)}, nil
	}
	resolved, err := t.skills.Resolve(skill)
	if err != nil {
		return ToolResult{}, err
	}
	if state != nil && len(resolved.ToolNames) > 0 {
		state.UnlockTools(resolved.ToolNames)
	}
	slog.Info("模型按需加载技能", "req_id", reqIDOf(state), "skill", resolved.ID, "tools", strings.Join(resolved.ToolNames, ","))
	return ToolResult{Content: fmt.Sprintf("### 技能：%s（%s）\n%s", resolved.Name, resolved.ID, resolved.Instructions)}, nil
}
