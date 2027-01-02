package radarjobs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"stock-dojo/internal/store"
)

// runSessionBrief 生成集合竞价预案或盘后复盘总结，并通过飞书 P1 卡片入队推送。
func (m *Manager) runSessionBrief(ctx context.Context, cfg Config, notifier *FeishuNotifier, phase string, now time.Time) bool {
	if m.svc == nil || notifier == nil {
		return false
	}
	report, err := m.svc.LatestReport(ctx, cfg.MasterID)
	if err != nil || report == nil || report.TradeDate != now.Format(time.DateOnly) {
		return false
	}
	briefCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
	brief, err := m.svc.GenerateSessionBrief(briefCtx, phase, report)
	cancel()
	if err != nil {
		slog.Warn("生成时段预案简报失败", "phase", phase, "error", err)
		return false
	}

	eventType := EventAuctionBrief
	titlePrefix := "集合竞价预案"
	expiresAt, _ := time.ParseInLocation("2006-01-02 15:04", report.TradeDate+" 09:32", now.Location())
	if !expiresAt.After(now) {
		expiresAt = now.Add(5 * time.Minute)
	}
	if phase == "close" {
		eventType = EventCloseReview
		titlePrefix = "盘后复盘与明日预案"
		expiresAt, _ = time.ParseInLocation("2006-01-02 15:04", report.TradeDate+" 23:59", now.Location())
	}

	var bodyLines []string
	if strings.TrimSpace(brief.MarketSummary) != "" {
		bodyLines = append(bodyLines, "**盘面主线**："+brief.MarketSummary)
	}
	if len(brief.HoldingPlans) > 0 {
		bodyLines = append(bodyLines, "**持仓应对**：\n- "+strings.Join(brief.HoldingPlans, "\n- "))
	}
	if len(brief.WatchFocus) > 0 {
		bodyLines = append(bodyLines, "**重点观察**：\n- "+strings.Join(brief.WatchFocus, "\n- "))
	}

	headerTitle := fmt.Sprintf("【%s】%s · %s", titlePrefix, brief.MasterName, report.TradeDate)
	spec := FeishuCardSpec{
		EventType:   eventType,
		Action:      ActionBrief,
		Priority:    PriorityP1,
		HeaderTitle: headerTitle,
		MetaLine:    "**核心定调**：" + brief.Headline,
		BodyLines:   bodyLines,
		RiskNote:    brief.RiskNote,
		Footer:      fmt.Sprintf("自动时间锚点 · 行情时点 %s", report.CapturedAt),
	}
	sig := store.TradingSignal{
		TradeDate:   report.TradeDate,
		EventType:   eventType,
		Action:      ActionBrief,
		Priority:    PriorityP1,
		MasterID:    brief.MasterID,
		Title:       headerTitle,
		Summary:     brief.Headline,
		Reason:      brief.MarketSummary,
		RiskNote:    brief.RiskNote,
		GuardStatus: "passed",
		CreatedNS:   now.UnixNano(),
	}
	dedupKey := fmt.Sprintf("%s/%s/%s", eventType, report.TradeDate, brief.MasterID)
	if _, err := notifier.EnqueueSignal(ctx, sig, spec, dedupKey, expiresAt); err != nil {
		slog.Warn("登记时段预案通知失败", "phase", phase, "error", err)
		return false
	}
	return true
}

// briefSlotDue 判断指定时间锚点是否已进入可触发窗口。
func briefSlotDue(now time.Time, at string, window time.Duration, completed bool) bool {
	if completed || strings.TrimSpace(at) == "" {
		return false
	}
	start, err := time.ParseInLocation("2006-01-02 15:04", now.Format(time.DateOnly)+" "+at, now.Location())
	return err == nil && !now.Before(start) && now.Before(start.Add(window))
}
