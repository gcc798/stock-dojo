package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/store"
	"time"
)

// poolReadTool 读取既有三日票池，查询不会触发同步或外部行情。
type poolReadTool struct {
	service *pools.Service   // 用于查询三日票池的业务服务
	now     func() time.Time // 可选上海时钟注入，默认使用当前上海时间
}

func (*poolReadTool) Name() string { return "get_three_day_pool" }

func (*poolReadTool) Description() string {
	return "读取三日票池本地归档或动态留存池，默认沪深主板。查询结果仅代表最近已同步数据。"
}

func (*poolReadTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"kind":       map[string]any{"type": "string", "enum": []string{"zt", "zb", "db", "rolling", "overview"}, "description": "涨停、炸板、断板、动态留存或摘要"},
		"date":       map[string]string{"type": "string", "description": "YYYY-MM-DD 或 all，逐日名单默认近三日合并"},
		"board":      map[string]any{"type": "string", "enum": []string{string(pools.MainBoards), string(pools.AllBoards)}},
		"include_st": map[string]string{"type": "boolean", "description": "只在用户明确要求看 ST 时开启；全部板块不自动包含 ST"},
	}}
}

func (t *poolReadTool) Execute(ctx context.Context, raw json.RawMessage, _ *RunState) (ToolResult, error) {
	var args struct {
		Kind      string           `json:"kind"`       // 所查询的票池或业务结果类型
		Date      string           `json:"date"`       // 该条记录所属的日期或发布时间
		Board     pools.BoardScope `json:"board"`      // 票池查询选择的上市板块
		IncludeST bool             `json:"include_st"` // 是否显式包含只读风险警示档案
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, err
	}
	if args.Board == "" {
		args.Board = pools.MainBoards
	}
	if args.Board != pools.MainBoards && args.Board != pools.AllBoards {
		return ToolResult{}, errors.New("板块范围无效")
	}
	now := market.ShanghaiNow()
	if t.now != nil {
		now = t.now()
	}
	options := pools.ReadOptions{Board: args.Board, IncludeST: args.IncludeST}
	if args.Kind == "" || args.Kind == "overview" || args.Kind == "rolling" {
		view, err := t.service.ReadOverview(ctx, args.Kind != "rolling", options)
		if err != nil {
			return ToolResult{}, err
		}
		latestDate := ""
		if len(view.Dates) > 0 {
			latestDate = view.Dates[0]
		}
		view.Rolling = slices.DeleteFunc(view.Rolling, func(row pools.RollingView) bool { return row.Status != store.PoolActive })
		total := len(view.Rolling)
		view.Rolling = view.Rolling[:min(total, 20)]
		return poolResult(view, total, latestDate, now)
	}
	if args.Date == "" {
		args.Date = "all"
	}
	if !store.ValidPoolType(args.Kind) || args.Date != "all" && !store.ValidPoolDate(args.Date) {
		return ToolResult{}, errors.New("票池类型或日期无效")
	}
	list, err := t.service.ReadDaily(ctx, args.Date, args.Kind, options)
	if err != nil {
		return ToolResult{}, err
	}
	latestDate := ""
	if len(list) > 0 {
		latestDate = list[0].TradeDate
	}
	return poolResult(list[:min(len(list), 20)], len(list), latestDate, now)
}

func poolResult(value any, total int, latestDate string, now time.Time) (ToolResult, error) {
	payload := map[string]any{"items": value, "total_rows": total, "limit": 20}
	if latestDate != "" {
		payload["latest_trade_date"] = latestDate
		if warn := snapshotStaleWarning(latestDate, now); warn != "" {
			payload["stale_warning"] = warn
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Content: string(raw)}, nil
}
