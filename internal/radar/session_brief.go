package radar

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

// sessionBriefTokenBudget 竞价预案与盘后复盘专项研判的输出 Token 上限。
const sessionBriefTokenBudget = 1200

// SessionBrief 表示集合竞价预案或盘后复盘总结的结构化结果。
type SessionBrief struct {
	Phase         string   `json:"phase"`                   // 时段类型：auction（集合竞价）或 close（盘后复盘）
	TradeDate     string   `json:"trade_date"`              // 所属交易日 YYYY-MM-DD
	MasterID      string   `json:"master_id"`               // 研判大师标识
	MasterName    string   `json:"master_name"`             // 研判大师名称
	Headline      string   `json:"headline"`                // 一句话核心结论
	MarketSummary string   `json:"market_summary"`          // 大盘情绪、连板梯队与主线板块摘要
	HoldingPlans  []string `json:"holding_plans,omitempty"` // 逐只持仓标的的应对剧本
	WatchFocus    []string `json:"watch_focus,omitempty"`   // 重点观察标的与明日/开盘预案
	RiskNote      string   `json:"risk_note,omitempty"`     // 关键风险提示
	Fallback      bool     `json:"fallback,omitempty"`      // 是否由客观规则降级生成
}

// GenerateSessionBrief 基于最新客观报告与外部金十证据生成集合竞价预案或盘后复盘；模型不可用时自动降级为客观规则摘要。
func (s *Service) GenerateSessionBrief(ctx context.Context, phase string, report *Report) (*SessionBrief, error) {
	if report == nil {
		return nil, errors.New("缺少可用的看板报告")
	}
	master := s.Masters.Resolve(report.MasterID)
	brief := buildFallbackSessionBrief(phase, master.ID, master.Name, report)

	// 1：无模型凭据或模型处于熔断冷却时直接返回规则摘要，保证关键时间锚点不断档。
	if s.Inference.Provider == "deepseek" && strings.TrimSpace(s.Inference.APIKey) == "" {
		return brief, nil
	}
	if s.ModelBreaker != nil && s.ModelCoolingDown(time.Now()) {
		return brief, nil
	}

	// 2：拼装轻量上下文并调用模型生成结构化时段预案。
	var externalLines []string
	if s.External != nil {
		if snapshot, err := s.External.Snapshot(ctx); err == nil {
			sectors := make([]string, 0, 4)
			for _, sec := range report.HotSectors[:min(len(report.HotSectors), 4)] {
				sectors = append(sectors, sec.Name)
			}
			for _, ev := range snapshot.EvidenceAt(s.shanghaiNow(), sectors) {
				externalLines = append(externalLines, fmt.Sprintf("[%s %s] %s", ev.Kind, ev.At.Format("15:04"), ev.Text))
			}
		}
	}
	sysPrompt, userPrompt := buildSessionBriefPrompts(phase, master.Name, report, externalLines)

	var finish func(bool, time.Duration)
	if s.ModelBreaker != nil {
		var err error
		finish, err = s.ModelBreaker.Begin(time.Now())
		if err != nil {
			return brief, nil
		}
	}
	var llmResp struct {
		Headline      string   `json:"headline"`
		MarketSummary string   `json:"market_summary"`
		HoldingPlans  []string `json:"holding_plans"`
		WatchFocus    []string `json:"watch_focus"`
		RiskNote      string   `json:"risk_note"`
	}
	llmCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	_, _, _, err := s.Inference.CompleteJSONDetailed(llmCtx, sysPrompt, userPrompt, sessionBriefTokenBudget, false, &llmResp)
	cancel()
	if err == nil && strings.TrimSpace(llmResp.Headline) == "" {
		err = errors.New("时段简报返回标题为空")
	}
	if finish != nil {
		finish(utils.ClassifyDependencyFailure(err))
	}
	if err != nil {
		return brief, nil
	}

	brief.Headline = strings.TrimSpace(llmResp.Headline)
	if strings.TrimSpace(llmResp.MarketSummary) != "" {
		brief.MarketSummary = strings.TrimSpace(llmResp.MarketSummary)
	}
	if len(llmResp.HoldingPlans) > 0 {
		brief.HoldingPlans = llmResp.HoldingPlans
	}
	if len(llmResp.WatchFocus) > 0 {
		brief.WatchFocus = llmResp.WatchFocus
	}
	if strings.TrimSpace(llmResp.RiskNote) != "" {
		brief.RiskNote = strings.TrimSpace(llmResp.RiskNote)
	}
	brief.Fallback = false
	return brief, nil
}

func buildSessionBriefPrompts(phase, masterName string, report *Report, externalLines []string) (string, string) {
	phaseTitle := "集合竞价定型预案（09:26）"
	goal := "给出开盘前 3 分钟可执行的总基调、每只持仓股的开盘应对剧本（明确高开兑现/低开防守及 T+1 约束）、以及开盘最值得盯紧的 1-3 只核心观察标的。"
	if phase == "close" {
		phaseTitle = "盘后复盘总结与明日计划（15:20）"
		goal = "总结今日大盘情绪周期与主线演变、逐只复盘当前持仓表现并给出明日操作预案、提炼明日重点观察方向与避坑要点。"
	}
	sys := fmt.Sprintf(`你是实战交易导师「%s」。当前任务是生成「%s」。
%s
要求：
1. 严格基于给定客观行情、持仓 T+1 状况和金十外部证据，严禁编造价格、成交额或未出现的新闻。
2. 语言克制、简练、直接可落地，适合手机飞书卡片快速阅读。
3. 仅输出合法 JSON：{"headline":"一句话总纲","market_summary":"80字内盘面与主线结论","holding_plans":["持仓应对1"],"watch_focus":["观察要点1"],"risk_note":"40字内核心风险"}`,
		masterName, phaseTitle, goal)

	var b strings.Builder
	fmt.Fprintf(&b, "交易日：%s | 行情时点：%s | 时段：%s\n", report.TradeDate, report.CapturedAt, report.SessionState)
	if len(report.Indices) > 0 {
		var parts []string
		for _, idx := range report.Indices[:min(len(report.Indices), 4)] {
			parts = append(parts, fmt.Sprintf("%s %.2f(%+.2f%%)", idx.Name, idx.Price, idx.PctChg))
		}
		fmt.Fprintf(&b, "主要指数：%s\n", strings.Join(parts, " / "))
	}
	if report.Breadth != nil {
		fmt.Fprintf(&b, "市场广度：涨停 %d / 炸板 %d / 跌停 %d / 最高连板 %d / 两市成交 %.0f亿\n",
			report.Breadth.LimitUpCount, report.Breadth.BrokenBoardCount, report.Breadth.LimitDownCount, report.Breadth.MaxConsecutive, report.Breadth.TotalAmountYi)
	}
	if len(report.HotSectors) > 0 {
		var secs []string
		for _, sec := range report.HotSectors[:min(len(report.HotSectors), 5)] {
			secs = append(secs, fmt.Sprintf("%s(%+.2f%%)", sec.Name, sec.PctChg))
		}
		fmt.Fprintf(&b, "领涨板块：%s\n", strings.Join(secs, "、"))
	}
	if len(report.Watchlist) > 0 {
		b.WriteString("持仓与自选：\n")
		for _, w := range report.Watchlist[:min(len(report.Watchlist), 8)] {
			status := "观察"
			extra := ""
			if w.Position != nil && w.Position.TotalShares > 0 {
				status = fmt.Sprintf("持仓%d手(可用%d手,均价%.2f,盈亏%+.2f%%)",
					w.Position.TotalLots, w.Position.AvailableLots, w.Position.AvgCost, w.Position.UnrealizedPct)
			} else if w.WatchStatus == "holding" {
				status = fmt.Sprintf("持仓(成本%.2f,盈亏%+.2f%%)", w.CostPrice, w.ProfitPct)
			}
			if w.OpenPrice > 0 {
				extra = fmt.Sprintf(" 开盘%+.2f%%", w.OpenPct)
			}
			fmt.Fprintf(&b, "- %s %s [%s] 现价%.2f(%+.2f%%)%s\n", w.Code, w.Name, status, w.Price, w.PctChg, extra)
		}
	}
	if len(report.Candidates) > 0 {
		b.WriteString("前排候选：\n")
		for _, c := range report.Candidates[:min(len(report.Candidates), 5)] {
			poolTag := ""
			if c.ThreeDayPool != nil && c.ThreeDayPool.Status == "active" {
				poolTag = fmt.Sprintf(" [三日池留存%d天]", c.ThreeDayPool.RetentionDays)
			}
			fmt.Fprintf(&b, "- %s %s 现价%.2f(%+.2f%%) 综合分%.1f%s\n", c.Code, c.Name, c.Price, c.PctChg, c.Score, poolTag)
		}
	}
	if len(externalLines) > 0 {
		b.WriteString("金十外部证据：\n")
		for _, line := range externalLines {
			b.WriteString("- " + line + "\n")
		}
	}
	return sys, b.String()
}

func buildFallbackSessionBrief(phase, masterID, masterName string, report *Report) *SessionBrief {
	headline := "集合竞价定型，聚焦核心承接与持仓防守"
	if phase == "close" {
		headline = "当日收盘归档，复盘持仓得失与明日预案"
	}
	var marketParts []string
	if len(report.Indices) > 0 {
		idx := report.Indices[0]
		marketParts = append(marketParts, fmt.Sprintf("%s %+.2f%%", idx.Name, idx.PctChg))
	}
	if report.Breadth != nil {
		marketParts = append(marketParts, fmt.Sprintf("涨停 %d / 炸板 %d / 跌停 %d，最高 %d 板",
			report.Breadth.LimitUpCount, report.Breadth.BrokenBoardCount, report.Breadth.LimitDownCount, report.Breadth.MaxConsecutive))
	}
	if len(report.HotSectors) > 0 {
		marketParts = append(marketParts, "领涨板块："+report.HotSectors[0].Name)
	}
	var holdingPlans []string
	for _, w := range report.Watchlist {
		isHolding := w.WatchStatus == "holding" || (w.Position != nil && w.Position.TotalShares > 0)
		if !isHolding {
			continue
		}
		availNote := ""
		if w.Position != nil && w.Position.TotalShares > 0 && w.Position.AvailableLots == 0 {
			availNote = "（今日 T+1 锁仓）"
		}
		holdingPlans = append(holdingPlans, fmt.Sprintf("%s %s：现价 %.2f（%+.2f%%）%s，按既定防守位观察承接",
			w.Code, w.Name, w.Price, w.PctChg, availNote))
	}
	var watchFocus []string
	for _, c := range report.Candidates[:min(len(report.Candidates), 3)] {
		watchFocus = append(watchFocus, fmt.Sprintf("%s %s（%+.2f%%，客观分 %.1f）", c.Code, c.Name, c.PctChg, c.Score))
	}
	return &SessionBrief{
		Phase:         phase,
		TradeDate:     report.TradeDate,
		MasterID:      masterID,
		MasterName:    masterName,
		Headline:      headline,
		MarketSummary: strings.Join(marketParts, "；"),
		HoldingPlans:  holdingPlans,
		WatchFocus:    watchFocus,
		RiskNote:      "当前为客观规则摘要，严控追高与仓位节奏。",
		Fallback:      true,
	}
}
