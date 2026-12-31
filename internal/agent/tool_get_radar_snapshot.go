package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"strings"
)

// RadarSnapshotTool 读取本机 SQLite 中当前大师最新一次实战看板快照（0ms，零外部网络请求），为对话提供全市场大局观上下文。
type RadarSnapshotTool struct {
	store knowledge.RadarStore
}

// Name 返回实战看板快照读取工具名称。
func (t *RadarSnapshotTool) Name() string { return "get_radar_snapshot" }

// Description 返回工具职责说明。
func (t *RadarSnapshotTool) Description() string {
	return "读取本机最新一次实战看板扫描结果（0ms），获取大盘四大指数、全市场涨停/炸板/跌停情绪周期、连板天梯、领涨主线板块、今日精选新机会与高分观察池。"
}

// Parameters 返回无参 JSON Schema。
func (t *RadarSnapshotTool) Parameters() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

// Execute 从本地 SQLite 解析最新看板快照并提炼为结构化大局观摘要。
func (t *RadarSnapshotTool) Execute(ctx context.Context, _ json.RawMessage, state *RunState) (ToolResult, error) {
	if t.store == nil {
		return ToolResult{}, errors.New("未启用实战看板存储")
	}
	masterID := knowledge.DefaultMasterID
	if state != nil && strings.TrimSpace(state.MasterID) != "" {
		masterID = state.MasterID
	}
	rec, err := t.store.LatestRadarReport(ctx, masterID)
	if err != nil {
		return ToolResult{Content: "本机尚未有该大师的实战看板扫描快照，请提醒用户可先在实战看板点一次「快刷盘面」。"}, nil
	}

	// 轻量解析所需字段，避免 agent 包反向依赖 radar 包。
	var snap struct {
		TradeDate    string                `json:"trade_date"`
		CapturedAt   string                `json:"captured_at"`
		SessionState string                `json:"session_state"`
		Indices      []market.IndexQuote   `json:"indices"`
		Breadth      *market.MarketBreadth `json:"breadth"`
		Ladder       *market.LimitUpLadder `json:"ladder"`
		HotSectors   []market.HotSector    `json:"hot_sectors"`
		FocusCodes   []string              `json:"focus_codes"`
		MarketView   *struct {
			CycleStage      string   `json:"cycle_stage"`
			Stance          string   `json:"stance"`
			SuggestedMaxPct float64  `json:"suggested_max_pct"`
			ActionBoundary  string   `json:"action_boundary"`
			NoBuyMode       bool     `json:"no_buy_mode"`
			NoBuyReason     string   `json:"no_buy_reason"`
			AvoidWarnings   []string `json:"avoid_warnings"`
		} `json:"market_view"`
		Candidates []struct {
			Code       string  `json:"code"`
			Name       string  `json:"name"`
			TrackName  string  `json:"track_name"`
			SectorName string  `json:"sector_name"`
			Price      float64 `json:"price"`
			PctChg     float64 `json:"pct_chg"`
			Turnover   float64 `json:"turnover"`
			Score      float64 `json:"score"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(rec.ReportJSON), &snap); err != nil {
		return ToolResult{}, fmt.Errorf("解析看板快照失败: %w", err)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "【最新实战看板全景快照（交易日 %s · 采集 %s · %s）】\n", snap.TradeDate, snap.CapturedAt, snap.SessionState)
	if len(snap.Indices) > 0 {
		var parts []string
		for _, idx := range snap.Indices {
			parts = append(parts, fmt.Sprintf("%s %.2f(%+.2f%%, %.0f亿)", idx.Name, idx.Price, idx.PctChg, idx.AmountYi))
		}
		fmt.Fprintf(&b, "大盘指数：%s\n", strings.Join(parts, "；"))
	}
	if br := snap.Breadth; br != nil {
		fmt.Fprintf(&b, "市场情绪：涨停 %d 家、炸板 %d 家（炸板率 %.1f%%）、跌停 %d 家、最高 %d 连板、两市成交 %.0f 亿\n",
			br.LimitUpCount, br.BrokenBoardCount, br.BrokenRatePct, br.LimitDownCount, br.MaxConsecutive, br.TotalAmountYi)
	}
	if mv := snap.MarketView; mv != nil {
		fmt.Fprintf(&b, "周期定调：%s｜倾向：%s｜建议仓位上限 ≤%.0f%%", mv.CycleStage, mv.Stance, mv.SuggestedMaxPct)
		if mv.ActionBoundary != "" {
			fmt.Fprintf(&b, "｜红线：%s", mv.ActionBoundary)
		}
		b.WriteByte('\n')
		if mv.NoBuyMode && mv.NoBuyReason != "" {
			fmt.Fprintf(&b, "新机会提示：宁缺毋滥空仓观望（%s）\n", mv.NoBuyReason)
		}
		if len(mv.AvoidWarnings) > 0 {
			fmt.Fprintf(&b, "避坑警示：%s\n", strings.Join(mv.AvoidWarnings, "；"))
		}
	}
	if snap.Ladder != nil && len(snap.Ladder.Tiers) > 0 {
		var parts []string
		for _, tier := range snap.Ladder.Tiers[:min(4, len(snap.Ladder.Tiers))] {
			var names []string
			for _, st := range tier.Stocks[:min(4, len(tier.Stocks))] {
				names = append(names, st.Name)
			}
			parts = append(parts, fmt.Sprintf("%s(%d只:%s)", tier.Label, tier.Count, strings.Join(names, "/")))
		}
		fmt.Fprintf(&b, "连板天梯：%s\n", strings.Join(parts, " | "))
	}
	if len(snap.HotSectors) > 0 {
		var parts []string
		for _, sec := range snap.HotSectors[:min(5, len(snap.HotSectors))] {
			parts = append(parts, fmt.Sprintf("%s(%+.2f%%, 涨停%d)", sec.Name, sec.PctChg, sec.LimitUpCount))
		}
		fmt.Fprintf(&b, "领涨主线板块：%s\n", strings.Join(parts, "、"))
	}
	if len(snap.Candidates) > 0 {
		b.WriteString("高分观察池前排：\n")
		for _, c := range snap.Candidates[:min(6, len(snap.Candidates))] {
			mark := ""
			if slices.Contains(snap.FocusCodes, c.Code) {
				mark = " [精选]"
			}
			fmt.Fprintf(&b, "- %s(%s)%s %.1f分 | %s | %s | 现价%.2f(%+.2f%%) 换手%.1f%%\n",
				c.Name, c.Code, mark, c.Score, c.TrackName, c.SectorName, c.Price, c.PctChg, c.Turnover)
		}
	}

	return ToolResult{Content: b.String()}, nil
}
