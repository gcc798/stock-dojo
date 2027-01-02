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
	"time"
)

// RadarSnapshotTool 读取本机 SQLite 中当前大师最新一次实战看板快照（0ms，零外部网络请求），为对话提供全市场大局观上下文。
type RadarSnapshotTool struct {
	store knowledge.RadarStore // 已发布看板报告的只读存储接口
	now   func() time.Time     // 可选上海时钟注入，默认使用当前上海时间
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
		TradeDate    string                `json:"trade_date"`    // 对应上海市场的交易日
		CapturedAt   string                `json:"captured_at"`   // 对应报告的采集时刻
		SessionState string                `json:"session_state"` // 报告所处的实际交易阶段
		Indices      []market.IndexQuote   `json:"indices"`       // 该次报告保存的大盘指数快照
		Breadth      *market.MarketBreadth `json:"breadth"`       // 涨跌停和封板率等市场情绪指标
		Ladder       *market.LimitUpLadder `json:"ladder"`        // 各连板梯队及股票分布
		HotSectors   []market.HotSector    `json:"hot_sectors"`   // 市场中涨幅或资金活跃的板块列表
		FocusCodes   []string              `json:"focus_codes"`   // 实际入选精选机会的证券代码
		MarketView   *struct {
			CycleStage      string   `json:"cycle_stage"`       // 研判识别的情绪或周期阶段
			Stance          string   `json:"stance"`            // 大师本轮的市场立场
			SuggestedMaxPct float64  `json:"suggested_max_pct"` // 研判建议的账户持仓上限百分比
			ActionBoundary  string   `json:"action_boundary"`   // 大师给出的行动边界
			NoBuyMode       bool     `json:"no_buy_mode"`       // 本轮是否触发停止新增精选的约束
			NoBuyReason     string   `json:"no_buy_reason"`     // 触发停止新增精选的原因
			AvoidWarnings   []string `json:"avoid_warnings"`    // 研判中需要规避的风险提示
		} `json:"market_view"` // 大师对市场环境的结构化判断
		Candidates []struct {
			Code       string  `json:"code"`        // 对应的业务状态码或标的标识
			Name       string  `json:"name"`        // 对象名称或证券简称
			TrackName  string  `json:"track_name"`  // 当前标的匹配的策略赛道名称
			SectorName string  `json:"sector_name"` // 标的归属或入池时关联的板块
			Price      float64 `json:"price"`       // 标的价格，进入领域对象后以元表示
			PctChg     float64 `json:"pct_chg"`     // 相对昨收的涨跌百分比
			Turnover   float64 `json:"turnover"`    // 行情换手指标
			Score      float64 `json:"score"`       // 用于筛选或展示的排序分数
		} `json:"candidates"` // 本轮经过筛选的候选标的
	}
	if err := json.Unmarshal([]byte(rec.ReportJSON), &snap); err != nil {
		return ToolResult{}, fmt.Errorf("解析看板快照失败: %w", err)
	}

	now := market.ShanghaiNow()
	if t.now != nil {
		now = t.now()
	}
	clock := market.ResolveMarketClock(now, nil)
	displayTradeDate := clock.NormalizeTradeDate(snap.TradeDate)
	if displayTradeDate == "" {
		displayTradeDate = snap.TradeDate
	}

	var b strings.Builder
	fmt.Fprintf(&b, "【最新实战看板全景快照（数据归属交易日 %s · 采集时间 %s · %s）】\n", displayTradeDate, snap.CapturedAt, snap.SessionState)
	if snap.TradeDate != "" && displayTradeDate != snap.TradeDate {
		fmt.Fprintf(&b, "时间校准提示：当前时刻（%s %s）处于「%s」，该快照虽采集于 %s，但其 A 股盘面数据实际属于最近已完成交易日 %s，严禁当作今日开收盘或当日实时盘面表述。\n",
			clock.Today, clock.Weekday, clock.MarketPhase, snap.CapturedAt, displayTradeDate)
	} else if !clock.IsCurrentTradingDayOpen() {
		fmt.Fprintf(&b, "市场状态提示：当前时刻（%s %s）处于「%s」，上述 A 股情绪与板块数据归属于最近已完成交易日 %s，请勿表述为“今日开盘/今日发酵”。\n",
			clock.Today, clock.Weekday, clock.MarketPhase, displayTradeDate)
	}
	if warn := snapshotStaleWarning(displayTradeDate, now); warn != "" {
		fmt.Fprintf(&b, "时效提示：%s\n", warn)
	}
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

// snapshotStaleWarning 判断本地快照交易日是否可能落后于当前时点，并给出防误判提示。
func snapshotStaleWarning(tradeDate string, now time.Time) string {
	snapDay, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(tradeDate), now.Location())
	if err != nil {
		return ""
	}
	today := now.Format(time.DateOnly)
	if tradeDate >= today {
		return ""
	}
	todayDay, _ := time.ParseInLocation(time.DateOnly, today, now.Location())
	calendarGap := int(todayDay.Sub(snapDay).Hours() / 24)
	isWeekday := now.Weekday() != time.Saturday && now.Weekday() != time.Sunday
	if isWeekday && now.Format("15:04") >= "09:30" {
		return fmt.Sprintf("当前数据所属交易日为 %s（早于今日 %s）。若今日已开市，严禁将其当作今日实时盘面下结论；涉及具体个股现价请调用 get_stock_quote 定向核实。", tradeDate, today)
	}
	if calendarGap > 3 {
		return fmt.Sprintf("当前数据所属交易日为 %s（距今已超过 %d 个自然日），可能已滞后于最新交易日，严禁直接当作最新盘面下结论；涉及具体个股现价请调用 get_stock_quote 定向核实。", tradeDate, calendarGap)
	}
	return ""
}
