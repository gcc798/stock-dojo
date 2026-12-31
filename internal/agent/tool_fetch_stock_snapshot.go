package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"stock-dojo/internal/market"
	"strings"
	"time"
)

// stockSnapshotTimeout 限制单次个股快照抓取时长。
const stockSnapshotTimeout = 12 * time.Second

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
		Code string `json:"code"` // 对应的业务状态码或标的标识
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
