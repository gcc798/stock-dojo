package radar

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

// 焦点筛选与分时抽样常量（明确宁缺毋滥的准入底线）。
const (
	maxFocusPicks         = 3    // 焦点新机会最多突出展示 3 只，避免选择困难
	minFastFocusScore     = 68.0 // 快刷模式进入焦点新机会的最低客观综合分
	minAIFocusScore       = 64.0 // 大师重评确认 focus 后的最低客观综合分
	maxFocusPullbackPct   = 4.5  // 较日内高点回撤达到该阈值则视为冲高回落陷阱，不入焦点
	defaultSparkMaxPoints = 48   // 迷你 SVG 分时图最大抽样点数
)

// BuildSessionGuide 根据用户指定模式与当前上海时间生成对应时段的实战看盘指引；mode 为空或 auto 时自动识别时段。
func BuildSessionGuide(mode string, now time.Time) *SessionGuide {
	cleanMode := strings.ToLower(strings.TrimSpace(mode))
	switch cleanMode {
	case "auction", "morning", "intraday", "closed":
	default:
		cleanMode = "auto"
	}

	effective := cleanMode
	if effective == "auto" {
		effective = detectTradingPhase(now)
	}

	switch effective {
	case "auction":
		return &SessionGuide{
			Mode:           cleanMode,
			EffectivePhase: "auction",
			PhaseLabel:     "集合竞价 09:15–09:29",
			Headline:       "先看昨涨停溢价与主线竞价强弱，09:20 前挂单可撤不做结论",
			Tips: []string{
				"重点观察昨日高标与连板梯队是否高开超预期，判断今日情绪承接。",
				"持仓股若竞价大幅低开且无板块共振，先定好开盘反抽减仓防守位。",
				"新机会在 09:25 竞价定型后再确认，严禁盲目排单追高。",
			},
		}
	case "morning":
		return &SessionGuide{
			Mode:           cleanMode,
			EffectivePhase: "morning",
			PhaseLabel:     "早盘黄金1小时 09:30–10:15",
			Headline:       "开盘 15 分钟多为情绪脉冲，盯首次分歧回踩分时均线的承接",
			Tips: []string{
				"早盘急拉偏离均价 >3% 不追高，耐心等回踩均价线不破且放量转强。",
				"重点对照「连板天梯」与「异动原因」，确认今天真主线再看前排焦点。",
				"持仓股可用仓位若冲高滞涨或跌破防守位，优先按剧本落袋或控仓。",
			},
		}
	case "intraday":
		return &SessionGuide{
			Mode:           cleanMode,
			EffectivePhase: "intraday",
			PhaseLabel:     "盘中持续跟踪",
			Headline:       "重承接、防炸板回落，优先守好持仓剧本并观察午后资金回流",
			Tips: []string{
				"中盘轮动杂毛多，若未出现明确主线共振，宁可空仓观望也不硬出手。",
				"已持仓标的盯住分时均价与 T+1 可用仓位，不因盘中震荡情绪化补仓。",
			},
		}
	default:
		return &SessionGuide{
			Mode:           cleanMode,
			EffectivePhase: "closed",
			PhaseLabel:     "盘后复盘总结",
			Headline:       "对照全天分时与连板梯队复盘得失，定好明日持仓预案与观察池",
			Tips: []string{
				"检查今日持仓每一笔买卖点在分时图上的位置，区分符合体系与冲动追高。",
				"看清当日涨停梯队与主线持续性，明早 09:25 竞价即可直接验证强弱。",
			},
		}
	}
}

func detectTradingPhase(now time.Time) string {
	if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
		return "closed"
	}
	hm := now.Hour()*100 + now.Minute()
	switch {
	case hm >= 915 && hm < 930:
		return "auction"
	case hm >= 930 && hm <= 1015:
		return "morning"
	case (hm > 1015 && hm <= 1130) || (hm >= 1300 && hm < 1500):
		return "intraday"
	default:
		return "closed"
	}
}

func beforeRegularTrading(now time.Time) bool {
	return now.Weekday() != time.Saturday && now.Weekday() != time.Sunday &&
		now.Hour()*60+now.Minute() < 9*60+30
}

// PrepareLiveIntraday 确保实时看板只渲染已核实交易日的曲线，并清理旧快照中无来源日期的分时。
func (r *Report) PrepareLiveIntraday(now time.Time) {
	r.IntradayPending = beforeRegularTrading(now)
	for _, cards := range [][]CandidateCard{r.Watchlist, r.Candidates} {
		for i := range cards {
			card := &cards[i]
			if r.IntradayPending || card.Intraday == nil || card.Intraday.TradeDate == "" || card.Intraday.TradeDate != r.TradeDate {
				card.Intraday = nil
				card.Sparkline = nil
			}
			if r.IntradayPending || card.OpenPrice <= 0 {
				card.OpenPrice = 0
				card.OpenPct = 0
			}
		}
	}
}

// SampleSparkline 将完整分钟分时序列均匀抽样为不超过 maxPoints 个轻量点，保留首尾点供 SVG 渲染。
func SampleSparkline(points []market.IntradayPoint, maxPoints int) []SparkPoint {
	if len(points) == 0 {
		return nil
	}
	if maxPoints <= 2 {
		maxPoints = defaultSparkMaxPoints
	}
	if len(points) <= maxPoints {
		out := make([]SparkPoint, 0, len(points))
		for _, pt := range points {
			out = append(out, SparkPoint{
				Minute: pt.Minute,
				Price:  round2(pt.Price),
				VWAP:   round2(pt.AvgPrice),
				PctChg: round2(pt.PctChg),
			})
		}
		return out
	}

	out := make([]SparkPoint, 0, maxPoints)
	step := float64(len(points)-1) / float64(maxPoints-1)
	lastIdx := -1
	for i := range maxPoints {
		idx := int(math.Round(float64(i) * step))
		if idx >= len(points) {
			idx = len(points) - 1
		}
		if idx == lastIdx {
			continue
		}
		lastIdx = idx
		pt := points[idx]
		out = append(out, SparkPoint{
			Minute: pt.Minute,
			Price:  round2(pt.Price),
			VWAP:   round2(pt.AvgPrice),
			PctChg: round2(pt.PctChg),
		})
	}
	return out
}

// ComputeAccountOverview 聚合用户账户总资金、所有持仓市值、总仓位占比、今日盈亏、券商同口径持仓盈亏与建议上限比对。
func ComputeAccountOverview(profile portfolio.AccountProfile, watchCards []CandidateCard, suggestedMaxPct float64) *AccountOverview {
	ov := &AccountOverview{
		TotalCapital:    round2(profile.TotalCapital),
		SuggestedMaxPct: round2(suggestedMaxPct),
	}
	for _, c := range watchCards {
		if c.Position == nil {
			continue
		}
		ov.TotalRealizedPnL += c.Position.RealizedPnL
		ov.TotalFees += c.Position.TotalFees
		ov.TotalTodayPnL += c.Position.TodayPnL
		if c.Position.TotalShares > 0 {
			ov.HoldingCount++
			mv := c.Position.MarketValue
			if mv == 0 {
				mv = c.Position.CostAmount
			}
			ov.TotalMarketValue += mv
			ov.TotalUnrealizedPnL += c.Position.UnrealizedPnL
			ov.TotalDilutedPnL += c.Position.TotalPnL
		} else if len(c.Position.TodayTrades) > 0 {
			// 与东方财富等券商 APP 日内规则保持一致：当日盘中清仓标的在日终清算前仍计入当日持仓盈亏，次日自动移出。
			ov.TotalDilutedPnL += c.Position.TotalPnL
		}
	}
	ov.TotalMarketValue = round2(ov.TotalMarketValue)
	ov.TotalTodayPnL = round2(ov.TotalTodayPnL)
	ov.TotalDilutedPnL = round2(ov.TotalDilutedPnL)
	ov.TotalUnrealizedPnL = round2(ov.TotalUnrealizedPnL)
	ov.TotalRealizedPnL = round2(ov.TotalRealizedPnL)
	ov.TotalFees = round2(ov.TotalFees)
	if ov.TotalCapital > 0 {
		ov.TotalPositionPct = round2(ov.TotalMarketValue / ov.TotalCapital * 100)
		ov.AvailableCash = round2(max(0.0, ov.TotalCapital-ov.TotalMarketValue))
		if ov.SuggestedMaxPct > 0 && ov.TotalPositionPct > ov.SuggestedMaxPct+5 {
			ov.Overweight = true
		}
	}
	ov.RiskFlags = ComputePortfolioRiskFlags(ov.TotalCapital, watchCards)
	return ov
}

// ReviewCandidateCodes 返回通过客观预筛且有当日分时的候选，用于判断是否值得提前重评。
func ReviewCandidateCodes(report *Report) []string {
	var codes []string
	for _, card := range report.Candidates {
		if card.Score >= minAIFocusScore && focusRiskEligible(card) &&
			card.Intraday != nil && card.Intraday.TradeDate == report.TradeDate && card.Intraday.PointsCount > 0 {
			codes = append(codes, card.Code)
		}
	}
	return codes
}

func focusRiskEligible(card CandidateCard) bool {
	return card.Monitor == nil && (card.Intraday == nil ||
		(!card.Intraday.BrokenLimitUp && card.Intraday.PullbackFromHighPct < maxFocusPullbackPct))
}

// SelectFocusCandidates 贯彻“宁缺毋滥、绝不硬推荐”原则，从客观候选池中筛选 0~3 只真正高胜率新机会。
func SelectFocusCandidates(report *Report) ([]string, bool, string) {
	if report == nil {
		return nil, true, "暂无盘面数据，暂不推荐任何新股。"
	}

	// 1：大盘处于明确退潮/冰点期或大师已直接给出空仓观望判定时，强制不推荐任何新股。
	if mv := report.MarketView; mv != nil {
		if !mv.Fallback && mv.NoBuyMode {
			reason := strings.TrimSpace(mv.NoBuyReason)
			if reason == "" {
				reason = "大师研判当前盘面盈亏比不足，建议空仓观望、优先管好现有持仓，不硬凑新机会。"
			}
			return nil, true, reason
		}
		if strings.Contains(mv.CycleStage, "冰点") || strings.Contains(mv.CycleStage, "退潮") {
			return nil, true, fmt.Sprintf("当前处于「%s」阶段（容错率低、亏钱效应占优），按体系宁缺毋滥，今日不硬推新机会，优先控仓与防守现有持仓。", mv.CycleStage)
		}
	}
	if b := report.Breadth; b != nil {
		if b.LimitDownCount >= 20 || (b.LimitUpCount > 0 && b.LimitUpCount < 25 && b.BrokenRatePct >= 35) {
			return nil, true, fmt.Sprintf("全市场跌停 %d 家、涨停 %d 家（炸板率 %.1f%%），情绪偏弱，宁可空仓观望也不硬出手。", b.LimitDownCount, b.LimitUpCount, b.BrokenRatePct)
		}
	}

	// 2：逐只校验候选项是否同时满足无监管红牌、未炸板、未大幅冲高回落与达标综合分。
	isAI := report.MarketView != nil && !report.MarketView.Fallback
	qualified := make([]CandidateCard, 0, len(report.Candidates))
	for _, c := range report.Candidates {
		if !focusRiskEligible(c) {
			continue
		}
		if isAI {
			if c.Verdict == nil || c.Verdict.Verdict != "focus" || c.Score < minAIFocusScore {
				continue
			}
		} else {
			if c.Score < minFastFocusScore {
				continue
			}
			if c.Intraday != nil && c.Intraday.AboveVWAPPct < -0.5 {
				continue
			}
		}
		qualified = append(qualified, c)
	}

	if len(qualified) == 0 {
		return nil, true, "本轮扫描未筛出同时满足主线共振、分时承接健康且无监管预警的高胜率新机会；按体系宁缺毋滥，今日先观望，下方观察池仅供跟踪盘面。"
	}

	slices.SortFunc(qualified, func(a, b CandidateCard) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Code, b.Code)
	})
	limit := min(maxFocusPicks, len(qualified))
	codes := make([]string, 0, limit)
	for i := range limit {
		codes = append(codes, qualified[i].Code)
	}
	return codes, false, ""
}

// BuildAvoidWarnings 从当日候选中自动提炼 1~3 条典型盘面陷阱（监管红牌、高位炸板、剧烈冲高回落），帮助新手避坑。
func BuildAvoidWarnings(report *Report) []string {
	if report == nil {
		return nil
	}
	var (
		monitored  []string
		brokenList []string
		pullbacks  []string
	)
	checkCard := func(c CandidateCard) {
		if c.Monitor != nil && len(monitored) < 3 {
			monitored = append(monitored, fmt.Sprintf("%s(%s)", c.Name, c.Monitor.Label))
		}
		if c.Intraday != nil && c.Intraday.BrokenLimitUp && len(brokenList) < 3 {
			brokenList = append(brokenList, fmt.Sprintf("%s(回撤%.1f%%)", c.Name, c.Intraday.PullbackFromHighPct))
		} else if c.Intraday != nil && c.Intraday.PullbackFromHighPct >= 5.0 && len(pullbacks) < 3 {
			pullbacks = append(pullbacks, fmt.Sprintf("%s(回撤%.1f%%)", c.Name, c.Intraday.PullbackFromHighPct))
		}
	}
	for _, c := range report.Watchlist {
		checkCard(c)
	}
	for _, c := range report.Candidates {
		checkCard(c)
	}

	var out []string
	if len(monitored) > 0 {
		out = append(out, "监管监控预警："+strings.Join(monitored, "、")+" 正处交易所监控期，波动剧烈，切忌盲目接力。")
	}
	if len(brokenList) > 0 {
		out = append(out, "炸板分歧警示："+strings.Join(brokenList, "、")+" 盘中触板炸开，未二次回封确认前不轻易接飞刀。")
	}
	if len(pullbacks) > 0 {
		out = append(out, "冲高回落警惕："+strings.Join(pullbacks, "、")+" 较日内高点大幅回落，严防追高脉冲套牢。")
	}
	return out
}

// SuggestedMaxPositionByCycle 按市场情绪周期映射默认的建议总仓位上限（%）与一句话行动红线。
func SuggestedMaxPositionByCycle(stage string) (float64, string) {
	switch {
	case strings.Contains(stage, "发酵") || strings.Contains(stage, "启动"):
		return 60, "聚焦主线前排核心或首次分歧承接，禁止去追后排跟风杂毛。"
	case strings.Contains(stage, "高潮"):
		return 40, "高潮次日最易分化，只做去弱留强与高抛锁利，严防一致加速接盘。"
	case strings.Contains(stage, "退潮"):
		return 20, "退潮期亏钱效应扩散，以控仓防守与减法为主，严禁逆势抄底补仓。"
	case strings.Contains(stage, "冰点"):
		return 15, "情绪冰点先等新周期试错信号出现，管住手保留现金即是胜利。"
	default:
		return 40, "震荡分化期轻指数重结构，只在主线核心回踩均线时小仓试错，绝不追高脉冲。"
	}
}
