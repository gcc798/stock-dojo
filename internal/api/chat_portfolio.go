package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

// buildLivePortfolioContext 每轮对话前从本机 SQLite 实时组装紧凑且精确的账户、持仓(T+1/双成本/盈亏)与自选摘要，
// 优先复用当日最新看板现价（0ms），缺失时读取本机共享报价，确保任意新建或看板会话都自带准确持仓上下文。
func buildLivePortfolioContext(ctx context.Context, deps Deps, masterID string) string {
	if deps.Portfolio == nil && deps.Watchlist == nil {
		return ""
	}
	prof := portfolio.DefaultAccountProfile()
	var trades []portfolio.PositionTrade
	if deps.Portfolio != nil {
		if ap, err := deps.Portfolio.GetAccountProfile(ctx); err == nil {
			prof = ap
		}
		if trs, err := deps.Portfolio.ListPositionTrades(ctx, ""); err == nil {
			trades = trs
		}
	}
	var watch []market.WatchlistItem
	if deps.Watchlist != nil {
		if wl, err := deps.Watchlist.ListWatchlist(ctx); err == nil {
			watch = wl
		}
	}
	if prof.TotalCapital <= 0 && len(trades) == 0 && len(watch) == 0 {
		return ""
	}

	now := market.ShanghaiNow()
	clock := deps.MarketClient.CachedMarketClock(now)
	today := clock.Today
	quoteTradeDate := clock.LatestTradingDay
	if quoteTradeDate == "" {
		quoteTradeDate = today
	}
	pnlLabel := "今日盈亏"
	shortPnLLabel := "今日"
	if !clock.IsCurrentTradingDayOpen() {
		pnlLabel = fmt.Sprintf("最近交易日(%s)收盘盈亏", quoteTradeDate)
		shortPnLLabel = fmt.Sprintf("最近交易日(%s)", quoteTradeDate)
	}
	type quickQuote struct {
		price     float64 // 快照现价，单位元
		prevClose float64 // 同一来源的昨收价，单位元
		pctChg    float64 // 相对昨收的涨跌百分比
	}
	quoteByCode := map[string]quickQuote{}
	marketCycleNote := ""
	if deps.RadarStore != nil {
		if rec, err := deps.RadarStore.LatestRadarReport(ctx, masterID); err == nil && rec.ReportJSON != "" {
			var rep struct {
				TradeDate    string `json:"trade_date"`    // 对应上海市场的交易日
				CapturedAt   string `json:"captured_at"`   // 对应报告的采集时刻
				SessionState string `json:"session_state"` // 报告所处的实际交易阶段
				MarketView   *struct {
					CycleStage      string  `json:"cycle_stage"`       // 研判识别的情绪或周期阶段
					Stance          string  `json:"stance"`            // 大师本轮的市场立场
					SuggestedMaxPct float64 `json:"suggested_max_pct"` // 研判建议的账户持仓上限百分比
				} `json:"market_view"` // 大师对市场环境的结构化判断
				Watchlist []struct {
					Code      string  `json:"code"`       // 对应的业务状态码或标的标识
					Price     float64 `json:"price"`      // 标的价格，进入领域对象后以元表示
					PrevClose float64 `json:"prev_close"` // 用于计算现价涨跌幅的昨收价
					PctChg    float64 `json:"pct_chg"`    // 相对昨收的涨跌百分比
				} `json:"watchlist"` // 看板报告中的自选标的列表
			}
			if json.Unmarshal([]byte(rec.ReportJSON), &rep) == nil {
				if rep.MarketView != nil {
					marketCycleNote = fmt.Sprintf("最新看板(数据交易日 %s · 采集 %s · %s)：%s · %s · 建议仓位≤%.0f%%",
						clock.NormalizeTradeDate(rep.TradeDate), rep.CapturedAt, rep.SessionState, rep.MarketView.CycleStage, rep.MarketView.Stance, rep.MarketView.SuggestedMaxPct)
				}
				if rep.TradeDate == quoteTradeDate || rep.TradeDate == today {
					for _, wc := range rep.Watchlist {
						if wc.Price > 0 {
							quoteByCode[wc.Code] = quickQuote{price: wc.Price, prevClose: wc.PrevClose, pctChg: wc.PctChg}
						}
					}
				}
			}
		}
	}

	tradesByCode := map[string][]portfolio.PositionTrade{}
	nameByCode := map[string]string{}
	watchByCode := map[string]market.WatchlistItem{}
	var codes []string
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
			codes = append(codes, code)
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

	// 看板缺价时仅使用同日共享报价，避免每轮对话预加载触发网络。
	var needCodes []string
	for _, code := range codes {
		if _, ok := quoteByCode[code]; !ok {
			needCodes = append(needCodes, code)
		}
	}
	if len(needCodes) > 0 && deps.MarketClient != nil {
		qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if qm, err := deps.MarketClient.LatestQuotes(qCtx, needCodes); err == nil {
			for code, st := range qm {
				if st.Price > 0 && !st.SourceAt.IsZero() {
					stDate := clock.NormalizeTradeDate(st.SourceAt.In(now.Location()).Format(time.DateOnly))
					if stDate == quoteTradeDate {
						quoteByCode[code] = quickQuote{price: st.Price, prevClose: st.PrevClose, pctChg: st.PctChg}
					}
				}
			}
		}
		cancel()
	}

	var (
		totalMV      float64
		totalToday   float64
		totalDiluted float64
		holdingLines []string
		watchLines   []string
	)
	for _, code := range codes {
		q := quoteByCode[code]
		prevClose := q.prevClose
		if prevClose <= 0 && q.price > 0 && q.pctChg != -100 {
			prevClose = q.price / (1 + q.pctChg/100)
		}
		w, hasW := watchByCode[code]
		name := nameByCode[code]
		if name == "" {
			name = code
		}
		sum := portfolio.ComputePositionSummary(code, tradesByCode[code], today, q.price, prevClose, prof)
		if sum != nil {
			totalToday += sum.TodayPnL
			if sum.TotalShares > 0 {
				mv := sum.MarketValue
				if mv == 0 {
					mv = sum.CostAmount
				}
				totalMV += mv
				totalDiluted += sum.TotalPnL
				line := fmt.Sprintf("- %s(%s)：持仓%d手(今日可用%d手/锁%d手)，均价%.2f/含费摊薄%.3f",
					name, code, sum.TotalLots, sum.AvailableLots, sum.LockedLots, sum.AvgCost, sum.DilutedCost)
				if q.price > 0 {
					line += fmt.Sprintf("，现价%.2f(%+.2f%%)，持仓盈亏%+.2f元(%+.1f%%)，%s%+.2f元",
						q.price, q.pctChg, sum.TotalPnL, sum.TotalPnLPct, shortPnLLabel, sum.TodayPnL)
				}
				if sum.PositionPct > 0 {
					line += fmt.Sprintf("，占总仓%.1f%%", sum.PositionPct)
				}
				if hasW && w.EntryNote != "" {
					line += "，备注:" + w.EntryNote
				}
				holdingLines = append(holdingLines, line)
				continue
			}
			if len(sum.TodayTrades) > 0 {
				totalDiluted += sum.TotalPnL
				watchLines = append(watchLines, fmt.Sprintf("- %s(%s)：今日已清仓（当前观察中，当日盈亏%+.2f元，累计含费%+.2f元）",
					name, code, sum.TodayPnL, sum.TotalPnL))
				continue
			}
		}
		if hasW {
			if w.Status == "holding" && w.CostPrice > 0 {
				holdingLines = append(holdingLines, fmt.Sprintf("- %s(%s)：已持仓（成本%.2f）", name, code, w.CostPrice))
			} else {
				line := fmt.Sprintf("- %s(%s)：自选观察中", name, code)
				if w.EntryNote != "" {
					line += "（备注:" + w.EntryNote + "）"
				}
				watchLines = append(watchLines, line)
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "【用户真实实盘账户与持仓/自选快照（当前 %s %s · %s ｜ 行情归属交易日 %s，所有对话自动携带，勿反问持仓与成本）】\n",
		today, clock.Weekday, clock.MarketPhase, quoteTradeDate)
	if prof.TotalCapital > 0 {
		fmt.Fprintf(&b, "账户总资产：%.2f元｜证券市值：%.0f元（总仓位%.1f%%）｜%s：%+.2f元｜持仓盈亏(含税费)：%+.2f元\n",
			prof.TotalCapital, totalMV, totalMV/prof.TotalCapital*100, pnlLabel, totalToday, totalDiluted)
	} else if totalMV > 0 {
		fmt.Fprintf(&b, "证券市值：%.0f元｜%s：%+.2f元｜持仓盈亏(含税费)：%+.2f元\n", totalMV, pnlLabel, totalToday, totalDiluted)
	}
	if marketCycleNote != "" {
		b.WriteString(marketCycleNote + "\n")
	}
	if len(holdingLines) > 0 {
		b.WriteString("当前持仓：\n")
		for _, l := range holdingLines {
			b.WriteString(l + "\n")
		}
	} else {
		b.WriteString("当前持仓：空仓\n")
	}
	if len(watchLines) > 0 {
		b.WriteString("自选观察 / 今日已清仓：\n")
		for _, l := range watchLines {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}
