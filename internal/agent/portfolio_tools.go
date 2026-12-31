package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
)

const (
	portfolioQuoteTimeout = 5 * time.Second
	maxReturnedTrades     = 30
)

// PortfolioTool 允许 Agent 按需查询用户的真实账户总资金、全部持仓/自选汇总与精确到秒的逐笔买卖流水。
type PortfolioTool struct {
	portfolio market.PortfolioStore
	watchlist market.WatchlistStore
	client    *market.Client
}

// Name 返回持仓与交易流水查询工具名称。
func (t *PortfolioTool) Name() string { return "get_my_portfolio" }

// Description 返回工具职责说明，引导模型在复盘操作或核对多只持仓流水时按需调用。
func (t *PortfolioTool) Description() string {
	return "查询用户本机记录的真实账户总资金、全部持仓与自选观察的实时 T+1 可用/锁仓、双成本、今日盈亏与含税费持仓盈亏，以及精确到秒的逐笔买卖成交流水（支持传 6 位代码或简称查单股，不传则查全账户与近期流水）。"
}

// Parameters 返回工具入参 JSON Schema。
func (t *PortfolioTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"code": map[string]any{
				"type":        "string",
				"description": "可选：6 位 A 股代码或股票简称（如 002439 / 启明星辰）；留空则返回全账户持仓、自选与近期全部流水。",
			},
		},
	}
}

// Execute 读取本机账户、自选与逐笔流水，并补充最新实时报价核算精确盈亏与 T+1 仓位。
func (t *PortfolioTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	if t.portfolio == nil && t.watchlist == nil {
		return ToolResult{}, errors.New("未启用账户与持仓存储")
	}
	var args struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &args)
	query := strings.TrimSpace(args.Code)
	filterCode := market.ExtractCode(query)

	var (
		prof   = market.DefaultAccountProfile()
		trades []market.PositionTrade
		watch  []market.WatchlistItem
	)
	if t.portfolio != nil {
		if ap, err := t.portfolio.GetAccountProfile(ctx); err == nil {
			prof = ap
		}
		if trs, err := t.portfolio.ListPositionTrades(ctx, ""); err == nil {
			trades = trs
		}
	}
	if t.watchlist != nil {
		if wl, err := t.watchlist.ListWatchlist(ctx); err == nil {
			watch = wl
		}
	}

	// 支持按股票中文简称匹配代码。
	if filterCode == "" && query != "" {
		for _, w := range watch {
			if strings.Contains(w.Name, query) {
				filterCode = w.Code
				break
			}
		}
		if filterCode == "" {
			for _, tr := range trades {
				if strings.Contains(tr.Name, query) {
					filterCode = tr.Code
					break
				}
			}
		}
	}

	tradesByCode := map[string][]market.PositionTrade{}
	nameByCode := map[string]string{}
	watchByCode := map[string]market.WatchlistItem{}
	var allCodes []string
	seen := map[string]bool{}
	addCode := func(code, name string) {
		if code == "" {
			return
		}
		if name != "" && nameByCode[code] == "" {
			nameByCode[code] = name
		}
		if !seen[code] {
			seen[code] = true
			allCodes = append(allCodes, code)
		}
	}
	for _, w := range watch {
		watchByCode[w.Code] = w
		addCode(w.Code, w.Name)
	}
	for _, tr := range trades {
		tradesByCode[tr.Code] = append(tradesByCode[tr.Code], tr)
		addCode(tr.Code, tr.Name)
	}

	targetCodes := allCodes
	if filterCode != "" {
		targetCodes = []string{filterCode}
	}

	// 顺手通过腾讯极速批量接口补一次最新现价与昨收（~50ms，0 扶摇额度），确保盈亏计算精确到分。
	quotes := map[string]market.PoolStock{}
	if t.client != nil && len(targetCodes) > 0 {
		qCtx, cancel := context.WithTimeout(ctx, portfolioQuoteTimeout)
		if qm, err := t.client.FetchTencentBatchQuotesQuick(qCtx, targetCodes); err == nil {
			quotes = qm
		}
		cancel()
	}

	today := market.ShanghaiNow().Format("2006-01-02")
	var (
		b            strings.Builder
		totalMV      float64
		totalToday   float64
		totalDiluted float64
		holdingLines []string
		watchLines   []string
	)

	for _, code := range targetCodes {
		trs := tradesByCode[code]
		w, hasW := watchByCode[code]
		q := quotes[code]
		name := nameByCode[code]
		if name == "" {
			name = q.Name
		}
		if name == "" {
			name = code
		}
		prevClose := q.PrevClose
		if prevClose <= 0 && q.Price > 0 && q.PctChg != -100 {
			prevClose = q.Price / (1 + q.PctChg/100)
		}
		sum := market.ComputePositionSummary(code, trs, today, q.Price, prevClose, prof)
		if sum != nil {
			totalToday += sum.TodayPnL
			if sum.TotalShares > 0 {
				mv := sum.MarketValue
				if mv == 0 {
					mv = sum.CostAmount
				}
				totalMV += mv
				totalDiluted += sum.TotalPnL
				line := fmt.Sprintf("- %s(%s)：持仓 %d手（今日可用 %d手 / 今日锁仓 %d手），均价 %.2f / 含费摊薄 %.3f，现价 %.2f(%+.2f%%)，市值 %.0f元(占总资金 %.1f%%)，持仓盈亏 %+.2f元(%+.2f%%)，今日盈亏 %+.2f元",
					name, code, sum.TotalLots, sum.AvailableLots, sum.LockedLots,
					sum.AvgCost, sum.DilutedCost, q.Price, q.PctChg, mv, sum.PositionPct,
					sum.TotalPnL, sum.TotalPnLPct, sum.TodayPnL)
				if hasW && w.EntryNote != "" {
					line += "，备注：" + w.EntryNote
				}
				holdingLines = append(holdingLines, line)
				continue
			}
			if len(sum.TodayTrades) > 0 {
				totalDiluted += sum.TotalPnL
				watchLines = append(watchLines, fmt.Sprintf("- %s(%s)：今日已清仓（当前观察中），现价 %.2f(%+.2f%%)，当日盈亏 %+.2f元，累计含费盈亏 %+.2f元",
					name, code, q.Price, q.PctChg, sum.TodayPnL, sum.TotalPnL))
				continue
			}
		}
		if hasW {
			line := fmt.Sprintf("- %s(%s)：自选观察中（未持仓），现价 %.2f(%+.2f%%)", name, code, q.Price, q.PctChg)
			if w.EntryNote != "" {
				line += "，备注：" + w.EntryNote
			}
			watchLines = append(watchLines, line)
		}
	}

	fmt.Fprintf(&b, "【用户真实实盘账户与持仓明细（统计日期 %s）】\n", today)
	if prof.TotalCapital > 0 {
		posPct := totalMV / prof.TotalCapital * 100
		fmt.Fprintf(&b, "账户总资产：%.2f 元｜当前持仓市值：%.2f 元（总仓位 %.1f%%）｜估算可用现金：%.2f 元｜今日盈亏：%+.2f 元｜持仓盈亏(含税费)：%+.2f 元\n",
			prof.TotalCapital, totalMV, posPct, max(0.0, prof.TotalCapital-totalMV), totalToday, totalDiluted)
	} else {
		fmt.Fprintf(&b, "账户总资产：未录入｜当前持仓市值：%.2f 元｜今日盈亏：%+.2f 元｜持仓盈亏(含税费)：%+.2f 元\n",
			totalMV, totalToday, totalDiluted)
	}
	fmt.Fprintf(&b, "账户费率：双向佣金万%.1f（最低%.0f元）+ 卖出印花税千%.1f\n",
		prof.CommissionRate*10000, prof.MinCommission, prof.StampDutyRate*1000)

	if len(holdingLines) > 0 {
		b.WriteString("\n【当前持仓】\n")
		for _, l := range holdingLines {
			b.WriteString(l + "\n")
		}
	} else {
		b.WriteString("\n【当前持仓】无持仓（空仓）\n")
	}
	if len(watchLines) > 0 {
		b.WriteString("\n【自选观察 / 今日已清仓】\n")
		for _, l := range watchLines {
			b.WriteString(l + "\n")
		}
	}

	// 附带精确到秒的逐笔买卖流水（最近 30 笔）。
	var filteredTrades []market.PositionTrade
	for _, tr := range trades {
		if filterCode != "" && tr.Code != filterCode {
			continue
		}
		filteredTrades = append(filteredTrades, tr)
	}
	if len(filteredTrades) > 0 {
		if len(filteredTrades) > maxReturnedTrades {
			filteredTrades = filteredTrades[len(filteredTrades)-maxReturnedTrades:]
		}
		b.WriteString("\n【逐笔成交流水（按时间正序）】\n")
		for _, tr := range filteredTrades {
			sideCN := "买入"
			if tr.Side == "sell" {
				sideCN = "卖出"
			}
			fee := tr.Fee
			if fee <= 0 {
				fee = market.EstimateTradeFee(tr.Side, tr.Amount, prof)
			}
			fmt.Fprintf(&b, "- %s %s(%s) %s %d手(%d股) @ %.3f元（金额%.1f元，税费%.2f元）",
				tr.TradeTime, tr.Name, tr.Code, sideCN, tr.Lots, tr.Shares, tr.Price, tr.Amount, fee)
			if tr.Tag != "" {
				fmt.Fprintf(&b, " [%s]", tr.Tag)
			}
			if tr.Note != "" {
				fmt.Fprintf(&b, " 备注:%s", tr.Note)
			}
			b.WriteByte('\n')
		}
	}

	if state != nil {
		state.RecordToolTrace(t.Name())
	}
	return ToolResult{Content: b.String()}, nil
}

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

	if state != nil {
		state.RecordToolTrace(t.Name())
	}
	return ToolResult{Content: b.String()}, nil
}
