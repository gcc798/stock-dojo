package radar

import (
	"fmt"
	"strings"

	"stock-dojo/internal/knowledge"
)

func applyFallbackEvaluation(master knowledge.Master, report *Report) {
	report.MarketView = buildHeuristicMarketView(master, report)
	for i := range report.Watchlist {
		report.Watchlist[i].Verdict = buildFallbackStockVerdict(report.Watchlist[i])
	}
	for i := range report.Candidates {
		report.Candidates[i].Verdict = buildFallbackStockVerdict(report.Candidates[i])
	}
}

func buildHeuristicMarketView(master knowledge.Master, report *Report) *MasterMarketView {
	stage := "震荡分化"
	stance := "聚焦前排，控仓不追高"
	summary := fmt.Sprintf("当前处于 %s 时段，已完成全市场客观扫描。", report.SessionState)
	if b := report.Breadth; b != nil {
		switch {
		case b.LimitUpCount >= 70 && b.BrokenRatePct < 25:
			stage = "情绪发酵"
			stance = "聚焦主线前排核心"
		case b.LimitUpCount >= 50 && b.BrokenRatePct >= 35:
			stage = "高潮分化"
			stance = "去弱留强，严防后排冲高回落"
		case b.LimitDownCount >= 20 || (b.LimitUpCount < 30 && b.BrokenRatePct >= 35):
			stage = "退潮防守"
			stance = "控仓防守，只看不盲目出手"
		case b.LimitUpCount < 25:
			stage = "情绪冰点"
			stance = "等待新周期主线试错信号"
		}
		summary = fmt.Sprintf("全市场涨停 %d 家、炸板 %d 家（炸板率 %.1f%%）、跌停 %d 家，最高 %d 连板，两市成交约 %.0f 亿；按「%s」体系先定周期再决定出不出手。",
			b.LimitUpCount, b.BrokenBoardCount, b.BrokenRatePct, b.LimitDownCount, b.MaxConsecutive, b.TotalAmountYi, master.Name)
	}
	maxPct, boundary := SuggestedMaxPositionByCycle(stage)
	mainline := "暂未形成单一绝对主线，关注轮动节奏。"
	if len(report.HotSectors) > 0 {
		top := report.HotSectors[:min(3, len(report.HotSectors))]
		var names []string
		for _, sec := range top {
			names = append(names, fmt.Sprintf("%s(%+.2f%%)", sec.Name, sec.PctChg))
		}
		mainline = "当前领涨方向集中在 " + strings.Join(names, "、") + "，重点看前排承接与板块涨停梯队是否延续。"
	}
	return &MasterMarketView{
		CycleStage:      stage,
		Stance:          stance,
		SuggestedMaxPct: maxPct,
		ActionBoundary:  boundary,
		Summary:         summary,
		MainlineNote:    mainline,
		AvoidWarnings:   BuildAvoidWarnings(report),
		Fallback:        true,
	}
}

func buildFallbackStockVerdict(c CandidateCard) *MasterVerdict {
	v := "watch"
	isHolding := c.WatchStatus == "holding" || (c.Position != nil && c.Position.TotalShares > 0)
	if isHolding {
		if c.Score >= 70 && (c.Intraday == nil || !c.Intraday.BrokenLimitUp) {
			v = "hold"
		} else if c.Score < 52 || (c.Intraday != nil && c.Intraday.BrokenLimitUp) || c.Monitor != nil {
			v = "reduce"
		} else {
			v = "hold"
		}
	} else {
		if c.Monitor != nil {
			v = "avoid"
		} else if c.Score >= 72 && (c.Intraday == nil || (!c.Intraday.BrokenLimitUp && c.Intraday.PullbackFromHighPct < 4.5)) {
			v = "focus"
		} else if c.Score < 52 || (c.Intraday != nil && c.Intraday.PullbackFromHighPct >= 4.5) {
			v = "avoid"
		}
	}
	confirm := "盘中站稳分时均价上方且板块前排维持强势，承接良性后再考虑跟随。"
	trim := ""
	invalid := "若板块退潮、分时持续跌破均价或放量滞涨，则直接放弃观察。"
	if isHolding {
		confirm = "维持分时均价上方且量价健康可继续按原逻辑持有跟踪。"
		if c.Position != nil {
			if c.Position.AvailableLots > 0 {
				trim = fmt.Sprintf("今日可用 %d 手：若冲高偏离均价过大且量能滞涨，可先逢高减半锁利或做倒 T。", c.Position.AvailableLots)
			} else if c.Position.LockedLots > 0 {
				trim = fmt.Sprintf("今日新买 %d 手处于 T+1 锁定状态不可卖出，重点观察尾盘承接决定明日竞价去留。", c.Position.LockedLots)
			}
		} else {
			trim = "若日内冲高滞涨或偏离分时均线过远，可利用可用仓位分批高抛锁定利润。"
		}
		invalid = "若有效跌破分时均线或昨日关键支撑且反抽无力，按纪律减仓防守、切忌逆势补仓。"
	}
	thesis := fmt.Sprintf("综合分 %.1f，位于「%s」赛道。", c.Score, c.TrackName)
	risk := "切勿脱离大盘情绪与板块持续性孤立追高。"
	if c.Monitor != nil {
		risk = fmt.Sprintf("当前处于交易所「%s」区间，波动加剧且存在监管降温风险。", c.Monitor.Label)
	}
	return &MasterVerdict{
		Verdict:       v,
		VerdictLabel:  verdictLabel(v),
		StrategyTag:   c.TrackName,
		Thesis:        thesis,
		ConfirmSignal: confirm,
		TrimSignal:    trim,
		InvalidSignal: invalid,
		RiskNote:      risk,
	}
}
