package market

import (
	"fmt"
	"strings"
)

// ExtractFeatures 将原始多维行情快照翻译为来去由心体系可直接消费的确定性盘面特征。
func ExtractFeatures(snap *StockSnapshot) []string {
	if snap == nil {
		return nil
	}
	var features []string
	q := snap.Quote

	// 1：大盘与两市量能特征。
	if len(snap.Indices) > 0 {
		var parts []string
		for _, idx := range snap.Indices[:min(3, len(snap.Indices))] {
			parts = append(parts, fmt.Sprintf("%s %+.2f%%", idx.Name, idx.PctChg))
		}
		features = append(features, "大盘表现："+strings.Join(parts, "，"))
	}

	// 2：全市场情绪与连板高度特征。
	if b := snap.Breadth; b != nil {
		line := fmt.Sprintf("全市场情绪（%s）：涨停 %d 家、炸板 %d 家（炸板率 %.1f%%）、跌停 %d 家，最高连板 %d 板",
			b.TradeDate, b.LimitUpCount, b.BrokenBoardCount, b.BrokenRatePct, b.LimitDownCount, b.MaxConsecutive)
		if b.TotalAmountYi > 0 {
			line += fmt.Sprintf("，两市成交约 %.0f 亿元", b.TotalAmountYi)
		}
		features = append(features, line)
	}

	// 3：个股当日竞价与分时特征。
	if q.OpenPct >= 3.0 {
		features = append(features, fmt.Sprintf("早盘明显高开（%+.2f%%）", q.OpenPct))
	} else if q.OpenPct <= -3.0 {
		features = append(features, fmt.Sprintf("早盘明显低开（%+.2f%%）", q.OpenPct))
	}
	if snap.Intraday != nil {
		if snap.Intraday.BrokenLimitUp {
			features = append(features, fmt.Sprintf("盘中触及涨停后炸板回落（较最高点回撤 %.2f%%）", snap.Intraday.PullbackFromHighPct))
		} else if snap.Intraday.HitLimitUp {
			features = append(features, "封住涨停板")
		} else if snap.Intraday.PullbackFromHighPct >= 3.0 {
			features = append(features, fmt.Sprintf("日内明显冲高回落（较最高点回撤 %.2f%%）", snap.Intraday.PullbackFromHighPct))
		} else if snap.Intraday.ReboundFromLowPct >= 3.0 {
			features = append(features, fmt.Sprintf("日内探底回升（较最低点反弹 %.2f%%）", snap.Intraday.ReboundFromLowPct))
		}
	}

	// 4：量能变化与近 5 日趋势特征（由历史收盘日 K 线确定性计算）。
	if n := len(snap.RecentBars); n >= 5 {
		latest := snap.RecentBars[n-1]
		var sumAmt float64
		prevCount := min(5, n-1)
		for i := n - 1 - prevCount; i < n-1; i++ {
			sumAmt += snap.RecentBars[i].Amount
		}
		if avgAmt := sumAmt / float64(prevCount); avgAmt > 0 && latest.Amount > 0 {
			ratio := latest.Amount / avgAmt
			if ratio >= 1.6 {
				features = append(features, fmt.Sprintf("今日明显放量（成交额为近 %d 日均值的 %.2f 倍）", prevCount, ratio))
			} else if ratio <= 0.65 {
				features = append(features, fmt.Sprintf("今日明显缩量（成交额仅为近 %d 日均值的 %.2f 倍）", prevCount, ratio))
			}
		}
		baseClose := snap.RecentBars[n-min(6, n)].Close
		if baseClose > 0 {
			fiveDayPct := (latest.Close - baseClose) / baseClose * 100
			features = append(features, fmt.Sprintf("近 5 个交易日累计涨跌 %+.2f%%", fiveDayPct))
		}
		// 统计近期连续涨停板数。
		consec := 0
		limitThreshold := 9.5
		if snap.Intraday != nil && snap.Intraday.LimitUpPct >= 19 {
			limitThreshold = 19.5
		}
		for i := n - 1; i >= 0; i-- {
			if snap.RecentBars[i].PctChg >= limitThreshold {
				consec++
			} else {
				break
			}
		}
		if consec >= 2 {
			features = append(features, fmt.Sprintf("近期连续 %d 连板", consec))
		}
	}

	// 5：所属板块强弱对比特征。
	if len(snap.Sectors) > 0 {
		strongest := snap.Sectors[0]
		weakest := snap.Sectors[0]
		for _, sec := range snap.Sectors[1:] {
			if sec.PctChg > strongest.PctChg {
				strongest = sec
			}
			if sec.PctChg < weakest.PctChg {
				weakest = sec
			}
		}
		features = append(features, fmt.Sprintf("所属板块：最强「%s」(%+.2f%%)，最弱「%s」(%+.2f%%)", strongest.Name, strongest.PctChg, weakest.Name, weakest.PctChg))
	}

	return features
}

// BuildKnowledgeQuery 根据真实盘面特征拼接知识库检索词，使系统自动召回最对口的来去由心战法逻辑。
func BuildKnowledgeQuery(question string, snap *StockSnapshot) string {
	if snap == nil {
		return question
	}
	var cues []string
	if snap.Intraday != nil {
		if snap.Intraday.BrokenLimitUp {
			cues = append(cues, "炸板六原则 炸板回封 不及预期")
		} else if snap.Intraday.HitLimitUp {
			cues = append(cues, "涨停 龙头 前后排 题材持续性")
		} else if snap.Intraday.PullbackFromHighPct >= 3.0 {
			cues = append(cues, "冲高回落 题材持续性 量价背离 卖点")
		}
	}
	if snap.Quote.PctChg <= -4.0 {
		cues = append(cues, "大跌 破位 退潮 防守 止损")
	} else if snap.Quote.PctChg >= 5.0 {
		cues = append(cues, "主线 题材启动 量价 龙头地位")
	}
	if strings.Contains(snap.Stock.Industry, "证券") || strings.Contains(snap.Stock.Industry, "金融") {
		cues = append(cues, "证券 护盘 冲关 指数")
	}
	if len(snap.DragonTiger) > 0 {
		cues = append(cues, "龙虎榜 机构成本博弈 筹码")
	}
	for _, f := range snap.Features {
		if strings.Contains(f, "放量") {
			cues = append(cues, "放量 爆量 承接 分歧")
		}
		if strings.Contains(f, "缩量") {
			cues = append(cues, "缩量 量价背离 缩量加速")
		}
	}
	if len(cues) == 0 {
		cues = append(cues, "指数 情绪 题材 市场地位 量价")
	}
	return strings.TrimSpace(question + " " + strings.Join(cues, " "))
}

// FormatForPrompt 将多维盘面快照格式化为结构清晰、客观可核对的事实块供模型分析。
func FormatForPrompt(snap *StockSnapshot) string {
	if snap == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "【客观盘面快照（%s · %s · %s）】\n", snap.CapturedAt, snap.SessionState, snap.SourceNote)
	fmt.Fprintf(&b, "- 标的：%s（%s.%s）", snap.Stock.Name, snap.Stock.Code, strings.ToUpper(snap.Stock.Market))
	if snap.Stock.Industry != "" {
		fmt.Fprintf(&b, " · 行业：%s", snap.Stock.Industry)
	}
	if snap.Stock.Profile != "" {
		fmt.Fprintf(&b, " · 定位：%s", snap.Stock.Profile)
	}
	b.WriteByte('\n')

	q := snap.Quote
	clock := "源时点未确认"
	if !q.SourceAt.IsZero() {
		clock = q.SourceAt.In(ShanghaiNow().Location()).Format("2006-01-02 15:04:05")
		if q.BatchTime {
			clock += "（批次时点）"
		}
	}
	fmt.Fprintf(&b, "- 报价（来源 %s，%s）：最新价 %.2f（%+.2f%%），今开 %.2f（%+.2f%%），最高 %.2f（%+.2f%%），最低 %.2f（%+.2f%%），成交额 %.2f 亿元，换手率 %.2f%%，量比 %.2f\n",
		q.Source, clock, q.Price, q.PctChg, q.Open, q.OpenPct, q.High, q.HighPct, q.Low, q.LowPct, q.AmountYi, q.Turnover, q.VolumeRatio)

	if snap.Intraday != nil && snap.Intraday.Summary != "" {
		fmt.Fprintf(&b, "- 当日分时节奏：%s\n", snap.Intraday.Summary)
	}

	if len(snap.Indices) > 0 {
		var parts []string
		for _, idx := range snap.Indices {
			parts = append(parts, fmt.Sprintf("%s %.2f(%+.2f%%, %.0f亿)", idx.Name, idx.Price, idx.PctChg, idx.AmountYi))
		}
		fmt.Fprintf(&b, "- 大盘指数：%s\n", strings.Join(parts, "；"))
	}

	if br := snap.Breadth; br != nil {
		fmt.Fprintf(&b, "- 市场情绪（%s）：涨停 %d 家，炸板 %d 家（炸板率 %.1f%%），跌停 %d 家，最高连板 %d 板",
			br.TradeDate, br.LimitUpCount, br.BrokenBoardCount, br.BrokenRatePct, br.LimitDownCount, br.MaxConsecutive)
		if len(br.HighLeaders) > 0 {
			fmt.Fprintf(&b, "，高标代表：%s", strings.Join(br.HighLeaders, "、"))
		}
		b.WriteByte('\n')
	}

	if len(snap.Sectors) > 0 {
		var parts []string
		for _, s := range snap.Sectors {
			parts = append(parts, fmt.Sprintf("%s(%+.2f%%)", s.Name, s.PctChg))
		}
		fmt.Fprintf(&b, "- 所属概念/行业板块：%s\n", strings.Join(parts, "、"))
	}

	if n := len(snap.RecentBars); n > 0 {
		start := max(0, n-6)
		var parts []string
		for _, bar := range snap.RecentBars[start:] {
			parts = append(parts, fmt.Sprintf("%s 收%.2f(%+.2f%%, 额%.2f亿, 换手%.1f%%)",
				bar.TradeDate, bar.Close, bar.PctChg, bar.Amount/1e8, bar.Turnover))
		}
		fmt.Fprintf(&b, "- 近期日K走势：%s\n", strings.Join(parts, " | "))
	}

	if len(snap.DragonTiger) > 0 {
		var parts []string
		for _, item := range snap.DragonTiger {
			parts = append(parts, fmt.Sprintf("%s %s（净买 %+.0f 万）", item.TradeDate, item.Reason, item.NetBuyWan))
		}
		fmt.Fprintf(&b, "- 近期龙虎榜：%s\n", strings.Join(parts, "；"))
	}

	if len(snap.News) > 0 {
		b.WriteString("- 近期公告与资讯：\n")
		for _, item := range snap.News {
			fmt.Fprintf(&b, "  - [%s %s] %s\n", item.Kind, item.PublishedAt, item.Title)
		}
	}

	if len(snap.Features) > 0 {
		b.WriteString("- 系统预提取盘面特征：\n")
		for _, f := range snap.Features {
			fmt.Fprintf(&b, "  - %s\n", f)
		}
	}

	if len(snap.Missing) > 0 {
		fmt.Fprintf(&b, "- 本次暂未获取到的维度（严禁自行编造）：%s\n", strings.Join(snap.Missing, "、"))
	}
	return b.String()
}
