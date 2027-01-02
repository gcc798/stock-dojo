package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
	"strings"
	"time"
)

// 持仓工具的本地报价读取上限与逐笔流水返回条数。
const (
	// portfolioQuoteTimeout 读取持仓共享报价的最长等待时长
	portfolioQuoteTimeout = 5 * time.Second
	// maxReturnedTrades 单次持仓查询返回的最大流水条数
	maxReturnedTrades = 30
)

// PortfolioTool 允许 Agent 按需查询用户的真实账户总资金、全部持仓/自选汇总与精确到秒的逐笔买卖流水。
type PortfolioTool struct {
	portfolio portfolio.Store // 账户配置和交易流水读取端
	watchlist market.WatchlistStore // 自选股读取端
	client    *market.Client        // 读取共享本地报价的行情客户端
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
		Code string `json:"code"` // 对应的业务状态码或标的标识
	}
	_ = json.Unmarshal(raw, &args)
	query := strings.TrimSpace(args.Code)
	filterCode := market.ExtractCode(query)

	var (
		prof   = portfolio.DefaultAccountProfile()
		trades []portfolio.PositionTrade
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

	tradesByCode := map[string][]portfolio.PositionTrade{}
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

	// 读取共享最新报价，持仓查询不主动向供应商请求价格。
	quotes := map[string]market.PoolStock{}
	if t.client != nil && len(targetCodes) > 0 {
		qCtx, cancel := context.WithTimeout(ctx, portfolioQuoteTimeout)
		if qm, err := t.client.LatestQuotes(qCtx, targetCodes); err == nil {
			quotes = qm
		}
		cancel()
	}

	now := market.ShanghaiNow()
	clock := t.client.CachedMarketClock(now)
	today := clock.Today
	quoteTradeDate := clock.LatestTradingDay
	if quoteTradeDate == "" {
		quoteTradeDate = today
	}
	pnlLabel := "今日盈亏"
	if !clock.IsCurrentTradingDayOpen() {
		pnlLabel = fmt.Sprintf("最近交易日(%s)收盘盈亏", quoteTradeDate)
	}
	var (
		b            strings.Builder
		totalMV      float64
		totalToday   float64
		totalDiluted float64
		topHoldName  string
		topHoldMV    float64
		missingPrice int
		holdingLines []string
		watchLines   []string
	)

	for _, code := range targetCodes {
		trs := tradesByCode[code]
		w, hasW := watchByCode[code]
		q := quotes[code]
		if !freshHoldingQuote(q, market.ShanghaiNow()) {
			q = market.PoolStock{}
		}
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
		sum := portfolio.ComputePositionSummary(code, trs, today, q.Price, prevClose, prof)
		if sum != nil {
			totalToday += sum.TodayPnL
			if sum.TotalShares > 0 {
				mv := sum.MarketValue
				if mv == 0 {
					mv = sum.CostAmount
				}
				if q.Price <= 0 {
					missingPrice++
				} else if mv > topHoldMV {
					topHoldMV = mv
					topHoldName = fmt.Sprintf("%s(%s)", name, code)
				}
				totalMV += mv
				totalDiluted += sum.TotalPnL
				line := fmt.Sprintf("- %s(%s)：持仓 %d手（今日可用 %d手 / 今日锁仓 %d手），均价 %.2f / 含费摊薄 %.3f，现价 %.2f(%+.2f%%)，市值 %.0f元(占总资金 %.1f%%)，持仓盈亏 %+.2f元(%+.2f%%)，%s %+.2f元",
					name, code, sum.TotalLots, sum.AvailableLots, sum.LockedLots,
					sum.AvgCost, sum.DilutedCost, q.Price, q.PctChg, mv, sum.PositionPct,
					sum.TotalPnL, sum.TotalPnLPct, pnlLabel, sum.TodayPnL)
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

	fmt.Fprintf(&b, "【用户真实实盘账户与持仓明细（当前 %s %s · %s ｜ 行情归属交易日 %s）】\n", today, clock.Weekday, clock.MarketPhase, quoteTradeDate)
	if prof.TotalCapital > 0 {
		posPct := totalMV / prof.TotalCapital * 100
		fmt.Fprintf(&b, "账户总资产：%.2f 元｜当前持仓市值：%.2f 元（总仓位 %.1f%%）｜估算可用现金：%.2f 元｜%s：%+.2f 元｜持仓盈亏(含税费)：%+.2f 元\n",
			prof.TotalCapital, totalMV, posPct, max(0.0, prof.TotalCapital-totalMV), pnlLabel, totalToday, totalDiluted)
	} else {
		fmt.Fprintf(&b, "账户总资产：未录入｜当前持仓市值：%.2f 元｜%s：%+.2f 元｜持仓盈亏(含税费)：%+.2f 元\n",
			totalMV, pnlLabel, totalToday, totalDiluted)
	}
	fmt.Fprintf(&b, "账户费率：双向佣金万%.1f（最低%.0f元）+ 卖出印花税千%.1f\n",
		prof.CommissionRate*10000, prof.MinCommission, prof.StampDutyRate*1000)

	// 诚实披露账户单票集中度风险旗标（任一持仓缺价时不伪装正常）。
	if len(holdingLines) > 0 {
		if missingPrice > 0 {
			fmt.Fprintf(&b, "风控集中度旗标：存在 %d 只持仓缺少有效实时价，单票/板块集中度暂不可用（严禁按0元估算）\n", missingPrice)
		} else {
			denom := prof.TotalCapital
			if denom <= 0 {
				denom = totalMV
			}
			if denom > 0 && topHoldMV > 0 {
				topPct := topHoldMV / denom * 100
				level := "正常"
				if topPct >= 40 {
					level = "红灯超限（>40%）"
				} else if topPct >= 30 {
					level = "黄灯警戒（>30%）"
				}
				fmt.Fprintf(&b, "风控集中度旗标：单票最大仓位 %s 占比 %.1f%%（%s）\n", topHoldName, topPct, level)
			}
		}
	}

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
	var filteredTrades []portfolio.PositionTrade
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
				fee = portfolio.EstimateTradeFee(tr.Side, tr.Amount, prof)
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

	return ToolResult{Content: b.String()}, nil
}

func freshHoldingQuote(quote market.PoolStock, now time.Time) bool {
	return !quote.SourceAt.IsZero() && quote.SourceAt.In(now.Location()).Format(time.DateOnly) == now.Format(time.DateOnly)
}
