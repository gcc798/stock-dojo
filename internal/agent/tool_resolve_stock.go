package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"stock-dojo/internal/market"
	"strings"
	"unicode/utf8"
)

// 允许写入本地码表的俗称字符数范围。
const (
	// minStockAliasRunes 纳入简称识别的最少字符数
	minStockAliasRunes = 2
	// maxStockAliasRunes 允许保存的股票别名最大字符数
	maxStockAliasRunes = 12
)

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

// Execute 优先查询本地持久化码表；未命中时经免费行情源核验真实 A 股代码，并将别名与静态画像落库复用。
func (t *ResolveStockTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Query        string `json:"query"`         // 用于检索或精确匹配的输入文本
		OfficialName string `json:"official_name"` // 知识资料中标准化的称呼
		Profile      string `json:"profile"`       // 用于交接或展示的证券档案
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
