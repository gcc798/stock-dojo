package radar

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/market"
)

// 盘中时间折算常量（A 股全天连续竞价交易时长 240 分钟）。
const (
	// totalTradingMinutes 沪深市场正常连续交易的全天分钟数
	totalTradingMinutes     = 240.0
	minTradingProgressFloor = 0.08 // 开盘前十余分钟设下限，防止极早盘成交额被过度放大失真
)

// FactorScore 描述单个原子客观因子的得分（0~100）与可读解释。
type FactorScore struct {
	Key    string  `json:"key"`    // 因子标识（与 radar.json 中 weights 键一致）
	Label  string  `json:"label"`  // 中文因子名称
	Score  float64 `json:"score"`  // 标准化得分（0~100）
	Weight float64 `json:"weight"` // 在当前赛道中的归一化权重
	Detail string  `json:"detail"` // 客观数据依据说明
}

// FactorContext 汇总计算单只股票原子因子所需的全市场参考上下文。
type FactorContext struct {
	SectorRankScore   map[string]float64 // 板块名 -> 强弱排名分（0~100）
	SectorPctChg      map[string]float64 // 板块名 -> 当日涨跌幅（%）
	SectorLimitUpCnt  map[string]int     // 板块名 -> 当日涨停家数
	IndexAvgPctChg    float64            // 宽基指数平均涨跌幅（%）
	TradingProgress   float64            // 当日交易时间进度（0.08 ~ 1.0）
	MaxSectorLimitUps int                // 全市场最热板块的涨停家数（用于归一化）
}

// TradingDayProgress 计算给定上海时间在 A 股当日 240 分钟交易时段中的进度比例（用于盘中随时刷新时折算全天量能）。
func TradingDayProgress(now time.Time) float64 {
	if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
		return 1.0
	}
	mins := now.Hour()*60 + now.Minute()
	switch {
	case mins < 9*60+30:
		return 1.0 // 盘前或集合竞价阶段按完整历史日展示，不放大昨收数据
	case mins <= 11*60+30:
		elapsed := float64(mins - (9*60 + 30))
		return max(minTradingProgressFloor, elapsed/totalTradingMinutes)
	case mins < 13*60:
		return 0.5
	case mins < 15*60:
		elapsed := 120.0 + float64(mins-13*60)
		return min(1.0, elapsed/totalTradingMinutes)
	default:
		return 1.0
	}
}

// EstimateDailyAmountYi 根据盘中已交易进度折算全天预估成交额（亿元）。
func EstimateDailyAmountYi(amountYi, progress float64) float64 {
	if amountYi <= 0 {
		return 0
	}
	if progress <= 0 || progress >= 1 {
		return round2(amountYi)
	}
	return round2(amountYi / progress)
}

// PassHardFilters 按大师声明式硬过滤门槛判断标的是否有资格进入候选池（自选股由调用方豁免）。
func PassHardFilters(s market.PoolStock, estDailyAmtYi float64, f HardFilters) bool {
	if s.Code == "" || s.Price <= 0 {
		return false
	}
	if f.ExcludeST && s.HasRiskWarning() {
		return false
	}
	if f.MinEstDailyAmountYi > 0 && estDailyAmtYi < f.MinEstDailyAmountYi {
		return false
	}
	if f.MinTurnoverPct > 0 && s.Turnover < f.MinTurnoverPct {
		// 若官方涨停池标的因瞬时缺失换手率（0%）而未开启一字剔除，则不误杀真涨停龙头。
		if !(s.IsLimitUp && s.Turnover == 0 && !f.ExcludeOneWordLimitUp) {
			return false
		}
	}
	if f.MaxTurnoverPct > 0 && s.Turnover > f.MaxTurnoverPct {
		return false
	}
	if f.MinMarketCapYi > 0 && s.MarketCapYi > 0 && s.MarketCapYi < f.MinMarketCapYi {
		return false
	}
	if f.MaxMarketCapYi > 0 && s.MarketCapYi > 0 && s.MarketCapYi > f.MaxMarketCapYi {
		return false
	}
	if f.MaxPE > 0 && (s.PE <= 0 || s.PE > f.MaxPE) {
		return false
	}
	if f.MinPctChg != 0 && s.PctChg < f.MinPctChg {
		return false
	}
	if f.MaxPctChg != 0 && s.PctChg > f.MaxPctChg {
		return false
	}
	if f.ExcludeOneWordLimitUp && s.IsLimitUp && s.High > 0 && s.Low > 0 && math.Abs(s.High-s.Low) < 0.001 && s.Turnover < 1.5 {
		return false
	}
	return true
}

// AtomicFactorSet 聚合单只标的经确定性计算后的全部标准化原子因子（0~100）及关键派生指标。
type AtomicFactorSet struct {
	Scores         map[string]float64 // 因子键 -> 0~100 得分
	Available      map[string]bool    // 因子键 -> 本次是否存在有效原始数据（false 时赛道计分自动重归一化不拉低总分）
	Details        map[string]string  // 因子键 -> 中文依据
	EstDailyAmtYi  float64            // 盘中折算全天预估成交额（亿元）
	EstVolRatio5D  float64            // 折算成交额 / 近 5 日均额
	FiveDayPctChg  float64            // 近 5 日累计涨跌幅（%）
	ActiveDays15D  int                // 近 15 个交易日大阳/涨停活跃次数
	AboveMA20      bool               // 当前价是否站上 20 日均线
	FeatureSummary []string           // 提炼后的客观短标签（用于卡片与模型输入）
}

// ComputeAtomicFactors 结合实时报价、分时摘要、历史日 K 与板块/指数上下文计算全套客观原子因子。
func ComputeAtomicFactors(
	s market.PoolStock,
	bars []market.DailyBar,
	intraday *market.IntradaySummary,
	fctx FactorContext,
) AtomicFactorSet {
	out := AtomicFactorSet{
		Scores:        map[string]float64{},
		Available:     map[string]bool{},
		Details:       map[string]string{},
		EstDailyAmtYi: EstimateDailyAmountYi(s.AmountYi, fctx.TradingProgress),
	}

	sectorName := s.SectorName
	if sectorName == "" {
		sectorName = s.Industry
	}

	// 1：主线板块强弱排名与涨停聚集度（在有板块数据时计权，若整个板块数据源缺失则标记不可用由其余因子归一化）。
	hasSectorFeed := len(fctx.SectorRankScore) > 0
	secRank := fctx.SectorRankScore[sectorName]
	if secRank == 0 && s.Industry != "" {
		secRank = fctx.SectorRankScore[s.Industry]
	}
	out.Available["sector_rank_score"] = hasSectorFeed
	if !hasSectorFeed {
		out.Scores["sector_rank_score"] = 50
		out.Details["sector_rank_score"] = "板块排行暂缺（已跳过计权）"
	} else {
		// 非领涨前 10 板块但仍属于活跃标的时给基础分 35，避免一刀切 0 分。
		if secRank == 0 {
			secRank = 35
		}
		out.Scores["sector_rank_score"] = clampScore(secRank)
		if pct, ok := fctx.SectorPctChg[sectorName]; ok {
			out.Details["sector_rank_score"] = fmt.Sprintf("板块「%s」%+.2f%%", sectorName, pct)
		} else if pct, ok := fctx.SectorPctChg[s.Industry]; ok {
			out.Details["sector_rank_score"] = fmt.Sprintf("行业「%s」%+.2f%%", s.Industry, pct)
		} else if sectorName != "" {
			out.Details["sector_rank_score"] = fmt.Sprintf("所属「%s」", sectorName)
		} else {
			out.Details["sector_rank_score"] = "非当日领涨前排板块"
		}
	}

	ztCnt := fctx.SectorLimitUpCnt[sectorName]
	if ztCnt == 0 && s.Industry != "" {
		ztCnt = fctx.SectorLimitUpCnt[s.Industry]
	}
	hasZTFeed := fctx.MaxSectorLimitUps > 0
	out.Available["sector_limit_up_density"] = hasZTFeed
	if !hasZTFeed {
		out.Scores["sector_limit_up_density"] = 50
		out.Details["sector_limit_up_density"] = "涨停板块统计暂缺（已跳过计权）"
	} else {
		maxZT := max(fctx.MaxSectorLimitUps, 3)
		ztDensity := clampScore(25 + float64(ztCnt)/float64(maxZT)*75)
		if ztCnt >= 3 {
			ztDensity = max(ztDensity, 82)
		} else if ztCnt == 2 {
			ztDensity = max(ztDensity, 68)
		} else if ztCnt == 1 && s.IsLimitUp {
			ztDensity = max(ztDensity, 55)
		}
		out.Scores["sector_limit_up_density"] = ztDensity
		out.Details["sector_limit_up_density"] = fmt.Sprintf("同主线涨停 %d 家", ztCnt)
	}

	// 2：个股相对板块与相对大盘的超额强弱地位。
	secPct := fctx.SectorPctChg[sectorName]
	if secPct == 0 && s.Industry != "" {
		secPct = fctx.SectorPctChg[s.Industry]
	}
	relSec := s.PctChg - secPct
	out.Available["relative_strength_vs_sector"] = true
	out.Scores["relative_strength_vs_sector"] = clampScore(50 + relSec*5.5)
	out.Details["relative_strength_vs_sector"] = fmt.Sprintf("跑赢板块 %+.2f%%", relSec)

	relIdx := s.PctChg - fctx.IndexAvgPctChg
	out.Available["relative_strength_vs_index"] = true
	out.Scores["relative_strength_vs_index"] = clampScore(50 + relIdx*5.0)
	out.Details["relative_strength_vs_index"] = fmt.Sprintf("跑赢大盘 %+.2f%%", relIdx)

	// 3：连板高度、封单力度与炸板风险。
	boardScore := 42.0
	boardDetail := "非连板标的"
	switch {
	case s.IsLimitUp:
		boardScore = 76 + min(20, float64(max(s.ConsecutiveBoards, 1))*5)
		if s.SealAmountYi >= 1.0 {
			boardScore += 8
		} else if s.SealAmountYi >= 0.4 {
			boardScore += 4
		}
		if s.FirstSealTime != "" && s.FirstSealTime <= "10:00" {
			boardScore += 5
		}
		if s.BrokenCount > 0 {
			boardScore -= float64(min(s.BrokenCount, 3)) * 4
		}
		boardDetail = fmt.Sprintf("%d连板 · 封单 %.2f 亿", max(s.ConsecutiveBoards, 1), s.SealAmountYi)
		if s.FirstSealTime != "" {
			boardDetail += " · 首封 " + s.FirstSealTime[:min(5, len(s.FirstSealTime))]
		}
	case s.IsBrokenBoard:
		boardScore = 44 - float64(min(s.BrokenCount, 3))*5
		boardDetail = fmt.Sprintf("盘中炸板 %d 次", max(s.BrokenCount, 1))
	case s.YesterdayLimitUp:
		boardScore = 66 + clampFloat(s.PctChg*2, -18, 18)
		boardDetail = "近期强势/连板基因"
	}
	out.Available["board_height_and_seal"] = true
	out.Scores["board_height_and_seal"] = clampScore(boardScore)
	out.Details["board_height_and_seal"] = boardDetail

	// 4：分时均价（VWAP）强弱与冲高回撤控制。
	vwapScore := 50.0
	vwapDetail := "分时待补全"
	if intraday != nil {
		vwapScore = 58 + intraday.AboveVWAPPct*12 - intraday.PullbackFromHighPct*4 + intraday.ReboundFromLowPct*2.5
		if intraday.HitLimitUp && !intraday.BrokenLimitUp {
			vwapScore = max(vwapScore, 94)
		} else if intraday.BrokenLimitUp {
			vwapScore -= 12
		}
		vwapDetail = fmt.Sprintf("较均价 %+.2f%% · 高点回撤 %.2f%%", intraday.AboveVWAPPct, intraday.PullbackFromHighPct)
		out.Available["intraday_vwap_strength"] = true
	} else if s.High > 0 && s.Low > 0 && s.High > s.Low {
		pos := (s.Price - s.Low) / (s.High - s.Low)
		vwapScore = 30 + pos*65
		vwapDetail = fmt.Sprintf("日内振幅位置 %.0f%%", pos*100)
		out.Available["intraday_vwap_strength"] = true
	}
	out.Scores["intraday_vwap_strength"] = clampScore(vwapScore)
	out.Details["intraday_vwap_strength"] = vwapDetail

	// 5：主力资金净流入占比（无主力资金字段时标记不可用，避免硬按 50 分拉低高分标的）。
	flowScore := 50.0
	flowDetail := "主力资金暂缺（已跳过计权）"
	if s.AmountYi > 0 && s.MainFlowWan != 0 {
		flowRatio := (s.MainFlowWan / 1e4) / s.AmountYi * 100
		flowScore = 50 + flowRatio*2.8
		flowDetail = fmt.Sprintf("主力净流 %+.0f 万（占比 %+.1f%%）", s.MainFlowWan, flowRatio)
		out.Available["main_fund_flow"] = true
	}
	out.Scores["main_fund_flow"] = clampScore(flowScore)
	out.Details["main_fund_flow"] = flowDetail

	// 6：历史日 K 驱动的折算量比、近 15 日活跃度、均线多头结构与缩量回踩低吸。
	estVolRatio := s.VolumeRatio
	if estVolRatio <= 0 {
		estVolRatio = 1.0
	}
	maScore := 50.0
	maDetail := "历史K线待补全"
	pullbackScore := 40.0
	pullbackDetail := "非回踩形态"
	activeDays := 0
	if n := len(bars); n >= 5 {
		// 过滤掉可能重复的当日柱，用前 5 个完整收盘日算均额。
		closed := bars
		if len(closed) > 0 && closed[len(closed)-1].Amount > 0 && fctx.TradingProgress < 0.99 && math.Abs(closed[len(closed)-1].Close-s.Price) < 0.01 {
			closed = closed[:len(closed)-1]
		}
		if len(closed) >= 3 {
			cnt := min(5, len(closed))
			var sumAmt float64
			for i := len(closed) - cnt; i < len(closed); i++ {
				sumAmt += closed[i].Amount / 1e8
			}
			if avgYi := sumAmt / float64(cnt); avgYi > 0 && out.EstDailyAmtYi > 0 {
				estVolRatio = round2(out.EstDailyAmtYi / avgYi)
			}
		}
		baseClose := bars[max(0, n-6)].Close
		if baseClose > 0 {
			out.FiveDayPctChg = round2((s.Price - baseClose) / baseClose * 100)
		}
		// 近 15 日活跃天数（单日涨幅 >= 5% 或触及涨停）。
		start15 := max(0, n-15)
		for _, b := range bars[start15:] {
			if b.PctChg >= 5.0 {
				activeDays++
			}
		}
		out.ActiveDays15D = activeDays

		ma5 := avgClose(bars, 5, s.Price)
		ma10 := avgClose(bars, 10, s.Price)
		ma20 := avgClose(bars, 20, s.Price)
		out.AboveMA20 = ma20 > 0 && s.Price >= ma20

		maScore = 40
		if ma5 > 0 && s.Price >= ma5 {
			maScore += 18
		}
		if ma10 > 0 && s.Price >= ma10 {
			maScore += 14
		}
		if out.AboveMA20 {
			maScore += 14
		}
		if ma5 >= ma10 && ma10 >= ma20 && ma20 > 0 {
			maScore += 14
		}
		bias20 := 0.0
		if ma20 > 0 {
			bias20 = (s.Price - ma20) / ma20 * 100
		}
		if bias20 > 22 {
			maScore -= 15 // 过度偏离均线扣分，防追高
		}
		maDetail = fmt.Sprintf("偏离20日线 %+.1f%% · 近5日 %+.1f%%", bias20, out.FiveDayPctChg)

		// 平台回踩缩量低吸得分：近 15 日有活跃基因 + 当前站稳 10/20 日线附近 + 当日涨跌幅温和 + 未放巨量砸盘。
		if activeDays >= 1 && out.AboveMA20 && s.PctChg >= -4.0 && s.PctChg <= 5.0 {
			pullbackScore = 62
			if estVolRatio <= 0.95 {
				pullbackScore += 18 // 良性缩量回踩加分
			} else if estVolRatio <= 1.35 {
				pullbackScore += 10
			}
			if bias20 >= -1.0 && bias20 <= 8.0 {
				pullbackScore += 12
			}
			if intraday != nil && intraday.AboveVWAPPct >= -0.5 {
				pullbackScore += 8
			}
			pullbackDetail = fmt.Sprintf("活跃%d次 · 回踩20日线%+.1f%% · 量比%.2f", activeDays, bias20, estVolRatio)
		}
	}
	out.EstVolRatio5D = round2(estVolRatio)

	volScore := 45.0
	switch {
	case estVolRatio >= 1.3 && estVolRatio <= 2.8:
		volScore = 82 + (estVolRatio-1.3)*10
	case estVolRatio > 2.8 && estVolRatio <= 4.5:
		volScore = 80 - (estVolRatio-2.8)*8 // 过巨爆量适度谨慎
	case estVolRatio >= 0.9 && estVolRatio < 1.3:
		volScore = 65
	case estVolRatio > 4.5:
		volScore = 58
	default:
		volScore = 38
	}
	out.Available["est_volume_ratio_5d"] = true
	out.Scores["est_volume_ratio_5d"] = clampScore(volScore)
	out.Details["est_volume_ratio_5d"] = fmt.Sprintf("折算量比 %.2fx（预估全天 %.1f 亿）", estVolRatio, out.EstDailyAmtYi)

	hasBars := len(bars) >= 5
	out.Available["recent_activity_15d"] = hasBars || s.IsLimitUp || s.YesterdayLimitUp
	actScore := 30 + float64(activeDays)*18
	if !hasBars && (s.IsLimitUp || s.YesterdayLimitUp) {
		actScore = 72
	}
	out.Scores["recent_activity_15d"] = clampScore(actScore)
	out.Details["recent_activity_15d"] = fmt.Sprintf("近15日大阳/涨停 %d 次", activeDays)
	out.Available["ma_trend_structure"] = hasBars
	out.Scores["ma_trend_structure"] = clampScore(maScore)
	out.Details["ma_trend_structure"] = maDetail
	out.Available["pullback_shrink_volume"] = hasBars
	out.Scores["pullback_shrink_volume"] = clampScore(pullbackScore)
	out.Details["pullback_shrink_volume"] = pullbackDetail

	// 7：估值与市值稳健度（供趋势/价值流派大师调用）。
	valScore := 55.0
	valDetail := fmt.Sprintf("流通市值 %.0f 亿", s.MarketCapYi)
	if s.PE > 0 && s.PE <= 35 {
		valScore = 82 - (s.PE-10)*0.6
		valDetail = fmt.Sprintf("PE %.1f · 市值 %.0f 亿", s.PE, s.MarketCapYi)
	} else if s.PE > 35 && s.PE <= 80 {
		valScore = 60
		valDetail = fmt.Sprintf("PE %.1f · 市值 %.0f 亿", s.PE, s.MarketCapYi)
	} else if s.PE < 0 {
		valScore = 35
		valDetail = fmt.Sprintf("亏损(PE %.1f) · 市值 %.0f 亿", s.PE, s.MarketCapYi)
	}
	out.Available["valuation_score"] = s.PE != 0 || s.MarketCapYi > 0
	out.Scores["valuation_score"] = clampScore(valScore)
	out.Details["valuation_score"] = valDetail

	// 8：提炼精炼客观短标签供前端卡片和 AI Prompt 直接消费。
	if s.IsLimitUp {
		out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("%d连板", max(s.ConsecutiveBoards, 1)))
	} else if s.IsBrokenBoard {
		out.FeatureSummary = append(out.FeatureSummary, "盘中炸板")
	}
	if ztCnt >= 3 && sectorName != "" {
		out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("主线·%s(%d板)", sectorName, ztCnt))
	} else if sectorName != "" {
		out.FeatureSummary = append(out.FeatureSummary, sectorName)
	}
	if estVolRatio >= 1.5 {
		out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("折算放量%.1fx", estVolRatio))
	} else if estVolRatio > 0 && estVolRatio <= 0.7 {
		out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("缩量%.2fx", estVolRatio))
	}
	if intraday != nil {
		if intraday.AboveVWAPPct >= 0.8 {
			out.FeatureSummary = append(out.FeatureSummary, "站稳均价上方")
		} else if intraday.PullbackFromHighPct >= 3.0 {
			out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("冲高回撤%.1f%%", intraday.PullbackFromHighPct))
		}
	}
	if s.MainFlowWan >= 5000 {
		out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("主力+%.1f亿", s.MainFlowWan/1e4))
	} else if s.MainFlowWan <= -5000 {
		out.FeatureSummary = append(out.FeatureSummary, fmt.Sprintf("主力%.1f亿", s.MainFlowWan/1e4))
	}
	return out
}

// ScoreForTrack 按大师单条赛道的因子权重与理想换手/涨幅区间计算综合分（0~100）及可解释的因子拆解列表。
// 当某个外部辅助因子暂缺有效数据时，自动在其余有效因子间重新归一化权重，防止缺失数据拉垮真实评分。
func ScoreForTrack(fs AtomicFactorSet, s market.PoolStock, track TrackConfig) (float64, []FactorScore) {
	// 换手率健康度根据当前赛道的理想换手区间动态打分。
	turnScore := rangeScore(s.Turnover, track.IdealTurnoverMin, track.IdealTurnoverMax, 8.0)
	fs.Scores["turnover_health"] = turnScore
	fs.Available["turnover_health"] = s.Turnover > 0
	if s.Turnover > 0 {
		fs.Details["turnover_health"] = fmt.Sprintf("换手 %.2f%%（理想 %.0f~%.0f%%）", s.Turnover, track.IdealTurnoverMin, track.IdealTurnoverMax)
	} else {
		fs.Details["turnover_health"] = "换手率暂缺（已跳过计权）"
	}

	var availWeightSum, allWeightSum float64
	for key, w := range track.Weights {
		if w <= 0 {
			continue
		}
		allWeightSum += w
		if fs.Available == nil || fs.Available[key] {
			availWeightSum += w
		}
	}
	if allWeightSum <= 0 {
		return 50, nil
	}
	useAvailOnly := availWeightSum > 0

	total := 0.0
	breakdown := make([]FactorScore, 0, len(track.Weights))
	for key, w := range track.Weights {
		if w <= 0 {
			continue
		}
		isAvail := fs.Available == nil || fs.Available[key]
		effWeight := 0.0
		if useAvailOnly {
			if isAvail {
				effWeight = w / availWeightSum
			}
		} else {
			effWeight = w / allWeightSum
		}
		sc := fs.Scores[key]
		total += sc * effWeight
		breakdown = append(breakdown, FactorScore{
			Key:    key,
			Label:  factorLabel(key),
			Score:  round1(sc),
			Weight: round2(effWeight),
			Detail: fs.Details[key],
		})
	}

	// 若赛道限定了理想涨跌幅区间，超出区间时给予温和惩罚（防止追高或落入跌停弱票）。
	if track.IdealPctMax > track.IdealPctMin {
		pctPenalty := 0.0
		if s.PctChg < track.IdealPctMin {
			pctPenalty = min(14, (track.IdealPctMin-s.PctChg)*2.2)
		} else if s.PctChg > track.IdealPctMax {
			pctPenalty = min(14, (s.PctChg-track.IdealPctMax)*1.8)
		}
		total -= pctPenalty
	}

	slices.SortFunc(breakdown, func(a, b FactorScore) int {
		if a.Weight != b.Weight {
			if a.Weight > b.Weight {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	return round1(clampScore(total)), breakdown
}

func factorLabel(key string) string {
	labels := map[string]string{
		"sector_rank_score":           "主线板块强弱",
		"sector_limit_up_density":     "板块涨停聚集",
		"relative_strength_vs_sector": "板块相对地位",
		"relative_strength_vs_index":  "相对大盘强弱",
		"board_height_and_seal":       "连板与封单力度",
		"intraday_vwap_strength":      "分时均价承接",
		"est_volume_ratio_5d":         "折算量能倍数",
		"turnover_health":             "换手率健康度",
		"main_fund_flow":              "主力资金流向",
		"ma_trend_structure":          "均线趋势结构",
		"pullback_shrink_volume":      "缩量回踩低吸",
		"recent_activity_15d":         "近15日活跃度",
		"valuation_score":             "市值与估值",
	}
	if label, ok := labels[key]; ok {
		return label
	}
	return key
}

func avgClose(bars []market.DailyBar, window int, fallbackPrice float64) float64 {
	n := len(bars)
	if n == 0 {
		return fallbackPrice
	}
	cnt := min(window, n)
	var sum float64
	for i := n - cnt; i < n; i++ {
		sum += bars[i].Close
	}
	return sum / float64(cnt)
}

func rangeScore(val, lo, hi, falloff float64) float64 {
	if hi <= lo {
		return 65
	}
	if val >= lo && val <= hi {
		return 90
	}
	dist := 0.0
	if val < lo {
		dist = lo - val
	} else {
		dist = val - hi
	}
	return clampScore(90 - dist*(50.0/max(falloff, 1)))
}

func clampScore(v float64) float64 {
	return clampFloat(v, 0, 100)
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
