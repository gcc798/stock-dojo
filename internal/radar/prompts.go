package radar

import (
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
)

func buildRadarPrompts(master knowledge.Master, profile Profile, report *Report, knowledgeSnippets []string) (string, string) {
	var sys strings.Builder
	fmt.Fprintf(&sys, "你是「%s」，请严格以第一人称“我”的实战交易思想，用大白话对下面这份真实客观的 A 股盘面、用户持仓和候选池做结构化实战研判。\n", master.Name)
	if profile.AIGuidance != "" {
		sys.WriteString("研判纪律：" + profile.AIGuidance + "\n")
	}
	if len(master.Mind.Framework) > 0 {
		sys.WriteString("我的核心思想框架：\n")
		for _, layer := range master.Mind.Framework {
			fmt.Fprintf(&sys, "- %s：%s\n", layer.Layer, layer.Summary)
		}
	}
	if len(knowledgeSnippets) > 0 {
		sys.WriteString("\n参考知识库战法要点：\n")
		for _, sn := range knowledgeSnippets {
			sys.WriteString(sn)
		}
	}
	sys.WriteString(`
核心实战原则：
1. 宁缺毋滥，绝不硬推荐！如果大盘情绪偏弱、分歧混乱，或候选池里没有真正高盈亏比、主线共振且承接健康的标的，必须将 market_view.no_buy_mode 设为 true，不要为了凑数硬标 focus；最多只把最核心的 1~3 只标成 focus。
2. 对用户已持仓标的，必须严格遵守 A 股 T+1 规则：看清“今日可用手数”与“今日新买锁定手数”，给出明确的“持有条件 / 可用仓位止盈或做T提示(trim_signal) / 防守止损红线”，并点评今日已发生的加减仓操作点位是否追高。
3. 处于交易所「严重异动/重点监控」的股票禁止标为 focus。
4. 全程用新手也能 3 分钟看懂的清晰大白话，严禁编造任何未提供的价格或承诺盈利。

请严格只输出一个合法 JSON 对象，结构如下：
{
  "market_view": {
    "cycle_stage": "2-4字周期标签，如 启动/发酵/高潮/分化/退潮/冰点/震荡",
    "stance": "4-10字操作倾向，如 聚焦主线前排/轻仓低吸试错/控仓防守观望",
    "suggested_max_pct": 40,
    "action_boundary": "20-45字大白话今日行动红线（如：今日可做主线前排分歧，禁止追后排杂毛）",
    "summary": "60-120字第一人称大盘与情绪总评",
    "mainline_note": "40-90字主线题材阶段与持续性判断",
    "no_buy_mode": false,
    "no_buy_reason": "若 no_buy_mode 为 true，说明今天为什么建议空仓观望、不硬推新股",
    "avoid_warnings": ["1-2条今日盘面最容易坑人的陷阱警示"]
  },
  "stocks": [
    {
      "code": "6位股票代码",
      "verdict": "未持仓用 focus(重点新机会，宁缺毋滥最多3只) / watch(继续观察) / avoid(回避)；已持仓用 hold(持有观察) / reduce(警惕减仓) / avoid(破位防守)",
      "strategy_tag": "对应战法短标签，如 主线前排/分歧转一致/平台低吸/弱势回避",
      "thesis": "30-65字大白话讲清为什么选它（或当前持仓处境）与板块地位",
      "confirm_signal": "20-45字具体条件（未持仓：什么条件才算买点；已持仓：什么条件继续持有）",
      "trim_signal": "仅已持仓填写：20-45字结合今日可用仓位的止盈/减仓/做T提示；未持仓留空",
      "invalid_signal": "20-45字放弃或防守止损条件（未持仓不谈止损）",
      "risk_note": "15-35字最主要风险点"
    }
  ]
}
请覆盖输入中的全部自选股与候选股。`)

	var usr strings.Builder
	fmt.Fprintf(&usr, "采集时点：%s（%s · 交易日 %s）\n", report.CapturedAt, report.SessionState, report.TradeDate)
	if report.SessionGuide != nil {
		fmt.Fprintf(&usr, "当前看盘视角：%s（%s）\n", report.SessionGuide.PhaseLabel, report.SessionGuide.Headline)
	}
	if acc := report.Account; acc != nil && acc.TotalCapital > 0 {
		fmt.Fprintf(&usr, "用户账户：总资金 %.0f 元，当前持仓市值 %.0f 元（总仓位 %.1f%%），浮盈亏 %+.0f 元，持仓 %d 只\n",
			acc.TotalCapital, acc.TotalMarketValue, acc.TotalPositionPct, acc.TotalUnrealizedPnL, acc.HoldingCount)
	}
	if len(report.Indices) > 0 {
		var parts []string
		for _, idx := range report.Indices {
			parts = append(parts, fmt.Sprintf("%s %.2f(%+.2f%%, %.0f亿)", idx.Name, idx.Price, idx.PctChg, idx.AmountYi))
		}
		fmt.Fprintf(&usr, "大盘指数：%s\n", strings.Join(parts, "；"))
	}
	if b := report.Breadth; b != nil {
		fmt.Fprintf(&usr, "市场情绪：涨停 %d 家，炸板 %d 家（炸板率 %.1f%%），跌停 %d 家，最高 %d 连板，两市成交 %.0f 亿，高标：%s\n",
			b.LimitUpCount, b.BrokenBoardCount, b.BrokenRatePct, b.LimitDownCount, b.MaxConsecutive, b.TotalAmountYi, strings.Join(b.HighLeaders, "、"))
	}
	if lad := report.Ladder; lad != nil && len(lad.Tiers) > 0 {
		var parts []string
		for _, t := range lad.Tiers[:min(4, len(lad.Tiers))] {
			var names []string
			for _, st := range t.Stocks[:min(3, len(t.Stocks))] {
				names = append(names, st.Name)
			}
			parts = append(parts, fmt.Sprintf("%s(%d只:%s)", t.Label, t.Count, strings.Join(names, "/")))
		}
		fmt.Fprintf(&usr, "连板天梯：%s\n", strings.Join(parts, " | "))
	}
	if len(report.HotSectors) > 0 {
		var parts []string
		for _, sec := range report.HotSectors[:min(6, len(report.HotSectors))] {
			parts = append(parts, fmt.Sprintf("%s(%+.2f%%, 涨停%d, 主力%+.1f亿)", sec.Name, sec.PctChg, sec.LimitUpCount, sec.MainFlowYi))
		}
		fmt.Fprintf(&usr, "领涨主线板块：%s\n", strings.Join(parts, "；"))
	}

	if len(report.ExternalEvidence) > 0 {
		usr.WriteString("外部数据证据（金十，仅用于说明已知事件与待验证的关联，不能单独构成入选依据）：\n")
		for _, evidence := range report.ExternalEvidence {
			fmt.Fprintf(&usr, "- %s %s %q\n", evidence.Kind, evidence.At.In(market.ShanghaiNow().Location()).Format(time.DateTime), evidence.Text)
		}
	}

	writeCardLine := func(c CandidateCard) {
		holdLabel := "未持仓"
		if c.IsWatchlist {
			if c.Position != nil && c.Position.TotalShares > 0 {
				holdLabel = fmt.Sprintf("已持仓(共%d手/今日可用%d手/今日锁定%d手, 均价%.2f/摊薄%.2f, 占总资金%.1f%%, 浮盈%+.1f%%/%+.0f元)",
					c.Position.TotalLots, c.Position.AvailableLots, c.Position.LockedLots,
					c.Position.AvgCost, c.Position.DilutedCost, c.Position.PositionPct,
					c.Position.UnrealizedPct, c.Position.UnrealizedPnL)
			} else if c.WatchStatus == "holding" {
				holdLabel = fmt.Sprintf("已持仓(成本%.2f, 盈亏%+.1f%%)", c.CostPrice, c.ProfitPct)
			} else {
				holdLabel = "自选观察中"
			}
		}
		intraStr := ""
		if c.Intraday != nil {
			intraStr = fmt.Sprintf("均价偏离%+.2f%%/高点回撤%.1f%%", c.Intraday.AboveVWAPPct, c.Intraday.PullbackFromHighPct)
		}
		fmt.Fprintf(&usr, "- %s %s [%s | %s] 现价%.2f(%+.2f%%) 开盘%+.2f%% 换手%.1f%% 额%.1f亿(折算%.1f亿/5日量比%.2fx) 主力%+.0f万 板块:%s 5日%+.1f%% 评分%.1f %s 标签:%s",
			c.Code, c.Name, c.TrackName, holdLabel, c.Price, c.PctChg, c.OpenPct, c.Turnover, c.AmountYi, c.EstDailyAmtYi, c.EstVolRatio5D, c.MainFlowWan, c.SectorName, c.FiveDayPctChg, c.Score, intraStr, strings.Join(c.Tags, "/"))
		if c.Monitor != nil {
			fmt.Fprintf(&usr, " 【监管预警:%s】", c.Monitor.Label)
		}
		if c.Anomaly != nil {
			fmt.Fprintf(&usr, " 异动原因:%s", c.Anomaly.Content)
		}
		if c.Position != nil && len(c.Position.TodayTrades) > 0 {
			var tParts []string
			for _, tr := range c.Position.TodayTrades {
				sideCN := "买"
				if tr.Side == "sell" {
					sideCN = "卖"
				}
				tm := tr.TradeTime
				if len(tm) >= 19 {
					tm = tm[11:19]
				}
				tParts = append(tParts, fmt.Sprintf("%s %s%d手@%.2f", tm, sideCN, tr.Lots, tr.Price))
			}
			fmt.Fprintf(&usr, " 今日操作:%s", strings.Join(tParts, ";"))
		}
		if c.EntryNote != "" {
			fmt.Fprintf(&usr, " 用户备注:%s", c.EntryNote)
		}
		if len(c.DragonTiger) > 0 {
			fmt.Fprintf(&usr, " 龙虎榜:%s(%+.0f万)", c.DragonTiger[0].TradeDate, c.DragonTiger[0].NetBuyWan)
		}
		if len(c.News) > 0 {
			fmt.Fprintf(&usr, " 资讯:%s", c.News[0].Title)
		}
		usr.WriteByte('\n')
	}

	if len(report.Watchlist) > 0 {
		usr.WriteString("\n【用户自选/持仓区】\n")
		for _, c := range report.Watchlist {
			writeCardLine(c)
		}
	}
	if len(report.Candidates) > 0 {
		usr.WriteString("\n【客观初筛候选池】\n")
		for _, c := range report.Candidates {
			writeCardLine(c)
		}
	}
	return sys.String(), usr.String()
}
