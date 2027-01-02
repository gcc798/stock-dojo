package radar

import (
	"fmt"
	"math"
	"strings"

	"stock-dojo/internal/market"
)

const (
	singleStockWarnPct   = 30.0 // 单一标的集中度黄灯阈值（%）
	singleStockAlertPct  = 40.0 // 单一标的集中度红灯阈值（%）
	singleSectorWarnPct  = 45.0 // 单一板块集中度黄灯阈值（%）
	singleSectorAlertPct = 60.0 // 单一板块集中度红灯阈值（%）
)

var (
	intradayRecapHallucinations = []string{
		"今日收盘后", "收盘后复盘", "盘后复盘", "完整交易日复盘",
	}
	premarketAggressiveMarkers = []string{
		"立即买入", "马上买入", "立即加仓", "马上加仓",
	}
)

// BuildCardExplanations 为候选卡片生成结构化选股解释，严格区分 WhySelected（静态/因子）与 WhyNow（新鲜催化）及 observed/inferred。
func BuildCardExplanations(c CandidateCard, report *Report) *CardExplanations {
	exp := &CardExplanations{}

	// 1：WhySelected（客观观测部分：三日票池 + 有效正贡献因子）。
	if c.ThreeDayPool != nil && c.ThreeDayPool.Status != "" {
		exp.WhySelected = append(exp.WhySelected, ExplanationItem{
			Code:    "three_day_pool",
			Text:    fmt.Sprintf("命中三日票池（%s · 留存 %d 日 · %s）", c.ThreeDayPool.Status, c.ThreeDayPool.RetentionDays, c.ThreeDayPool.LastPoolTypes),
			Source:  "three_day_pool",
			Quality: "observed",
		})
	}
	for _, f := range c.Factors {
		if f.Score <= 0 || f.Weight <= 0 || f.Label == "" {
			continue
		}
		v := f.Score
		exp.WhySelected = append(exp.WhySelected, ExplanationItem{
			Code:    "factor_" + f.Key,
			Text:    fmt.Sprintf("%s（%.1f分）：%s", f.Label, f.Score, f.Detail),
			Source:  "radar_factor",
			Quality: "observed",
			Value:   &v,
		})
		if len(exp.WhySelected) >= 4 {
			break
		}
	}
	if c.Verdict != nil && strings.TrimSpace(c.Verdict.Thesis) != "" {
		exp.WhySelected = append(exp.WhySelected, ExplanationItem{
			Code:    "master_thesis",
			Text:    strings.TrimSpace(c.Verdict.Thesis),
			Source:  "master_ai",
			Quality: "inferred",
		})
	}

	// 2：WhyNow（仅接受带有效数据的实时盘面异动、分时节奏或带发布时间的新鲜公告/资讯）。
	degraded := c.DataQuality == string(market.QualityStale) || c.DataQuality == string(market.QualityFetchFailed) || c.Price <= 0
	if !degraded {
		pct := c.PctChg
		exp.WhyNow = append(exp.WhyNow, ExplanationItem{
			Code:    "realtime_move",
			Text:    fmt.Sprintf("最新价 %.2f 元，当日 %+.2f%%，换手 %.2f%%", c.Price, c.PctChg, c.Turnover),
			Source:  "realtime_quote",
			Quality: "observed",
			Value:   &pct,
		})
		if c.Anomaly != nil && strings.TrimSpace(c.Anomaly.Content) != "" {
			exp.WhyNow = append(exp.WhyNow, ExplanationItem{
				Code:    "stock_anomaly",
				Text:    strings.TrimSpace(c.Anomaly.Content),
				Source:  "stock_anomaly",
				Quality: "observed",
			})
		}
		for _, n := range c.News {
			if strings.TrimSpace(n.PublishedAt) == "" || strings.TrimSpace(n.Title) == "" {
				continue
			}
			exp.WhyNow = append(exp.WhyNow, ExplanationItem{
				Code:    "recent_notice",
				Text:    fmt.Sprintf("[%s] %s", n.PublishedAt, strings.TrimSpace(n.Title)),
				Source:  "news",
				Quality: "observed",
			})
			break
		}
	}
	if len(exp.WhyNow) == 0 {
		exp.WhyNow = append(exp.WhyNow, ExplanationItem{
			Code:    "awaiting_evidence",
			Text:    "当前缺少新鲜有效的盘中实时催化证据，待进一步确认",
			Source:  "radar_guardrail",
			Quality: "unknown",
		})
	}
	_ = report
	return exp
}

// ApplyDecisionGuardrails 在大师重评发布前执行交易时段与数据质量护栏，保留 RawVerdict / GuardrailReason 以便审计。
func ApplyDecisionGuardrails(report *Report) {
	if report == nil {
		return
	}
	phase := ""
	if report.SessionGuide != nil {
		phase = report.SessionGuide.EffectivePhase
	}
	isPremarket := phase == "auction" || report.SessionState == "集合竞价"
	isIntraday := phase == "morning" || phase == "intraday" || report.SessionState == "盘中实时" || report.SessionState == "午间休市"
	marketDegraded := len(report.Indices) == 0

	applyList := func(cards []CandidateCard) {
		for i := range cards {
			c := &cards[i]
			if c.Price <= 0 {
				c.DataQuality = string(market.QualityMissing)
			} else if marketDegraded {
				c.DataQuality = string(market.QualityPartial)
			} else if c.DataQuality == "" {
				c.DataQuality = string(market.QualityOK)
			}

			if c.Verdict != nil {
				c.Verdict.RawVerdict = c.Verdict.Verdict
				var reasons []string

				// 1：数据质量护栏：核心行情缺失或大盘指数缺失时，禁止输出 focus 精选。
				if (c.Price <= 0 || marketDegraded) && c.Verdict.Verdict == "focus" {
					c.Verdict.Verdict = "watch"
					c.Verdict.VerdictLabel = "待确认"
					reasons = append(reasons, "核心行情或大盘数据不完整，自动降级为待确认")
				}

				// 2：盘前/竞价时段护栏：收敛激进即时买入动作。
				if isPremarket {
					if c.Verdict.Verdict == "focus" {
						c.Verdict.Verdict = "watch"
						c.Verdict.VerdictLabel = "竞价待确认"
						reasons = append(reasons, "集合竞价阶段收敛激进精选，待开盘承接确认")
					}
					for _, m := range premarketAggressiveMarkers {
						if strings.Contains(c.Verdict.ConfirmSignal, m) {
							c.Verdict.ConfirmSignal = strings.ReplaceAll(c.Verdict.ConfirmSignal, m, "待开盘确认后再择机关注")
							reasons = append(reasons, "拦截盘前激进即时动作措辞")
						}
					}
				}

				// 3：盘中时段护栏：拦截“收盘后复盘”类时空错乱幻觉文案。
				if isIntraday {
					for _, h := range intradayRecapHallucinations {
						if strings.Contains(c.Verdict.Thesis, h) {
							c.Verdict.Thesis = strings.ReplaceAll(c.Verdict.Thesis, h, "盘中跟踪")
							reasons = append(reasons, "拦截盘中时段收盘复盘幻觉文案")
						}
					}
				}

				if len(reasons) > 0 {
					c.Verdict.GuardrailReason = strings.Join(reasons, "；")
				}
			}

			c.Explanations = BuildCardExplanations(*c, report)
		}
	}

	applyList(report.Candidates)
	applyList(report.Watchlist)
}

// ComputePortfolioRiskFlags 计算账户单票/单板块集中度风险旗标，任一持仓缺价或未分类时诚实降级为 unavailable。
func ComputePortfolioRiskFlags(totalCapital float64, watchlist []CandidateCard) *PortfolioRiskFlags {
	flags := &PortfolioRiskFlags{
		SingleStock:  ConcentrationRisk{Status: "ok", ThresholdPct: singleStockWarnPct},
		SingleSector: ConcentrationRisk{Status: "ok", ThresholdPct: singleSectorWarnPct},
	}

	var (
		holdingCount      int
		totalMarketValue  float64
		missingPriceCount int
		unclassifiedCount int
		topStockName      string
		topStockVal       float64
		sectorValues      = map[string]float64{}
	)

	for _, c := range watchlist {
		if c.Position == nil || c.Position.TotalShares <= 0 {
			continue
		}
		holdingCount++
		if c.Price <= 0 {
			missingPriceCount++
			continue
		}
		mv := c.Position.MarketValue
		if mv <= 0 {
			mv = float64(c.Position.TotalShares) * c.Price
		}
		totalMarketValue += mv
		if mv > topStockVal {
			topStockVal = mv
			topStockName = c.Name
			if topStockName == "" {
				topStockName = c.Code
			}
		}
		sec := strings.TrimSpace(c.SectorName)
		if sec == "" {
			unclassifiedCount++
		} else {
			sectorValues[sec] += mv
		}
	}

	flags.MissingPriceCount = missingPriceCount
	flags.UnclassifiedCount = unclassifiedCount
	if holdingCount == 0 {
		return flags
	}

	// 1：任一持仓缺实时价时，集中度全部降级为 unavailable，绝不把 0 元占位价算进分母伪装正常。
	if missingPriceCount > 0 {
		msg := fmt.Sprintf("存在 %d 只持仓缺少有效实时价，集中度风险暂不可用", missingPriceCount)
		flags.SingleStock = ConcentrationRisk{Status: "unavailable", Reason: msg}
		flags.SingleSector = ConcentrationRisk{Status: "unavailable", Reason: msg}
		return flags
	}

	denom := totalCapital
	if denom <= 0 {
		denom = totalMarketValue
	}
	if denom <= 0 {
		return flags
	}

	// 2：计算单一标的集中度。
	topStockPct := math.Round(topStockVal/denom*10000) / 100
	flags.SingleStock.TopName = topStockName
	flags.SingleStock.TopWeightPct = topStockPct
	switch {
	case topStockPct >= singleStockAlertPct:
		flags.SingleStock.Status = "alert"
		flags.SingleStock.ThresholdPct = singleStockAlertPct
		flags.SingleStock.Reason = fmt.Sprintf("单票 %s 仓位占比 %.1f%% 超过 %.0f%% 红线", topStockName, topStockPct, singleStockAlertPct)
	case topStockPct >= singleStockWarnPct:
		flags.SingleStock.Status = "warn"
		flags.SingleStock.ThresholdPct = singleStockWarnPct
		flags.SingleStock.Reason = fmt.Sprintf("单票 %s 仓位占比 %.1f%% 超过 %.0f%% 警戒线", topStockName, topStockPct, singleStockWarnPct)
	}

	// 3：计算单一板块集中度；存在未分类标的时诚实降级为 unavailable。
	if unclassifiedCount > 0 {
		flags.SingleSector = ConcentrationRisk{
			Status: "unavailable",
			Reason: fmt.Sprintf("存在 %d 只持仓缺少行业/板块分类，板块集中度暂不可用", unclassifiedCount),
		}
		return flags
	}

	var topSecName string
	var topSecVal float64
	for sec, val := range sectorValues {
		if val > topSecVal {
			topSecVal = val
			topSecName = sec
		}
	}
	topSecPct := math.Round(topSecVal/denom*10000) / 100
	flags.SingleSector.TopName = topSecName
	flags.SingleSector.TopWeightPct = topSecPct
	switch {
	case topSecPct >= singleSectorAlertPct:
		flags.SingleSector.Status = "alert"
		flags.SingleSector.ThresholdPct = singleSectorAlertPct
		flags.SingleSector.Reason = fmt.Sprintf("板块 %s 持仓占比 %.1f%% 超过 %.0f%% 红线，警惕同题材共振回撤", topSecName, topSecPct, singleSectorAlertPct)
	case topSecPct >= singleSectorWarnPct:
		flags.SingleSector.Status = "warn"
		flags.SingleSector.ThresholdPct = singleSectorWarnPct
		flags.SingleSector.Reason = fmt.Sprintf("板块 %s 持仓占比 %.1f%% 超过 %.0f%% 警戒线", topSecName, topSecPct, singleSectorWarnPct)
	}
	return flags
}
