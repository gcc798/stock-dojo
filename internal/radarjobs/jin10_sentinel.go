package radarjobs

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
)

// jin10MacroKeywords 触发零 Token 初筛的重大宏观、监管与市场异动关键词。
var jin10MacroKeywords = []string{
	"降准", "降息", "央行", "美联储", "非农", "CPI", "PMI", "关税", "制裁",
	"证监会", "国常会", "政治局", "印花税", "平准", "停牌", "立案调查", "重大重组", "业绩预亏", "业绩暴增",
}

// Jin10Sentinel 消费金十 7x24 增量发布事件，先零 Token 初筛再按需唤醒影响评估并推送飞书。
type Jin10Sentinel struct {
	now      func() time.Time
	cfg      Config
	db       *store.Store
	radarSvc *radar.Service
	notifier *FeishuNotifier
}

// NewJin10Sentinel 构造金十增量哨兵。
func NewJin10Sentinel(cfg Config, db *store.Store, radarSvc *radar.Service, notifier *FeishuNotifier) *Jin10Sentinel {
	return &Jin10Sentinel{
		now:      func() time.Time { return time.Now().In(time.FixedZone("CST", 8*3600)) },
		cfg:      cfg,
		db:       db,
		radarSvc: radarSvc,
		notifier: notifier,
	}
}

// HandlePublish 接收来自 internal/jin10 的增量发布数据并执行初筛与评估。
func (s *Jin10Sentinel) HandlePublish(ctx context.Context, kind string, payload any, at time.Time) {
	if s == nil || s.db == nil || s.radarSvc == nil {
		return
	}
	watchList, _ := s.db.ListWatchlist(ctx)
	var holdingNames, watchNames []string
	for _, item := range watchList {
		if strings.TrimSpace(item.Name) == "" {
			continue
		}
		if item.Status == "holding" {
			holdingNames = append(holdingNames, item.Name)
		} else {
			watchNames = append(watchNames, item.Name)
		}
	}

	switch kind {
	case "flash":
		stories, ok := payload.([]jin10.Story)
		if !ok {
			return
		}
		for _, story := range stories {
			text := strings.TrimSpace(story.Title + " " + story.Content)
			matched, directHolding := matchJin10Story(text, holdingNames, watchNames)
			if !matched {
				continue
			}
			headline := strings.TrimSpace(story.Title)
			if headline == "" {
				headline = strings.TrimSpace(story.Content)
			}
			s.evaluateAndEnqueue(ctx, radar.Jin10EventInput{
				Kind:          "flash",
				EventTime:     story.Time,
				Headline:      headline,
				Detail:        strings.TrimSpace(story.Content),
				HoldingNames:  holdingNames,
				WatchNames:    watchNames,
				DirectHolding: directHolding,
			}, "jin10_flash/"+story.ID, at)
		}
	case "calendar":
		events, ok := payload.([]jin10.Event)
		if !ok {
			return
		}
		for _, ev := range events {
			if !matchHighImpactCalendar(ev) {
				continue
			}
			detail := fmt.Sprintf("前值 %v / 预期 %v / 实际 %v %s", ev.Previous, ev.Consensus, ev.Actual, ev.Affect)
			dedup := fmt.Sprintf("jin10_cal/%s/%v/%s", at.Format(time.DateOnly), ev.Time, strings.TrimSpace(ev.Title))
			s.evaluateAndEnqueue(ctx, radar.Jin10EventInput{
				Kind:         "calendar",
				EventTime:    fmt.Sprint(ev.Time),
				Headline:     strings.TrimSpace(ev.Title),
				Detail:       strings.TrimSpace(detail),
				HoldingNames: holdingNames,
				WatchNames:   watchNames,
			}, dedup, at)
		}
	case "quotes":
		quotes, ok := payload.([]jin10.Quote)
		if !ok {
			return
		}
		for _, q := range quotes {
			pct, ok := parseFloatValue(q.Change)
			if !ok || math.Abs(pct) < s.cfg.Proactive.Jin10QuoteSwingPct {
				continue
			}
			headline := fmt.Sprintf("外围品种 %s（%s）显著异动 %+.2f%%", q.Name, q.Code, pct)
			detail := fmt.Sprintf("最新价 %v，涨跌幅 %+.2f%%", q.Last, pct)
			dir := "up"
			if pct < 0 {
				dir = "down"
			}
			dedup := fmt.Sprintf("jin10_quote/%s/%s/%s", at.Format(time.DateOnly), q.Code, dir)
			s.evaluateAndEnqueue(ctx, radar.Jin10EventInput{
				Kind:         "quote",
				EventTime:    fmt.Sprint(q.Time),
				Headline:     headline,
				Detail:       detail,
				HoldingNames: holdingNames,
				WatchNames:   watchNames,
			}, dedup, at)
		}
	}
}

func (s *Jin10Sentinel) evaluateAndEnqueue(ctx context.Context, in radar.Jin10EventInput, dedupKey string, at time.Time) {
	impact, err := s.radarSvc.EvaluateJin10Event(ctx, s.cfg.MasterID, in)
	if err != nil || impact == nil {
		return
	}
	priority := impact.Priority
	guardStatus := "passed"
	guardReason := ""
	// 夜间免打扰：P1 降级为 P2 静默归档，仅 P0 重大事件突破静音。
	if priority == PriorityP1 && inQuietHours(at.Format("15:04"), s.cfg.Proactive.Jin10QuietStart, s.cfg.Proactive.Jin10QuietEnd) {
		priority = PriorityP2
		guardStatus = "downgraded"
		guardReason = "夜间免打扰时段，P1 简报已转为看板静默归档"
	}

	title := fmt.Sprintf("【金十实时预警】%s", trimTitle(in.Headline, 36))
	bodyLines := []string{
		"**事件原文**：" + in.Headline,
		"**影响评估**：" + impact.ImpactSummary,
	}
	if len(impact.AffectedNames) > 0 {
		bodyLines = append(bodyLines, "**关联方向**："+strings.Join(impact.AffectedNames, "、"))
	}
	sig := store.TradingSignal{
		TradeDate:   at.Format(time.DateOnly),
		EventType:   EventJin10Alert,
		Action:      impact.Action,
		Priority:    priority,
		MasterID:    s.cfg.MasterID,
		Title:       title,
		Summary:     impact.ImpactSummary,
		Reason:      in.Headline,
		RiskNote:    impact.RiskNote,
		GuardStatus: guardStatus,
		GuardReason: guardReason,
		CreatedNS:   at.UnixNano(),
	}
	spec := FeishuCardSpec{
		EventType:   EventJin10Alert,
		Action:      impact.Action,
		Priority:    priority,
		HeaderTitle: title,
		MetaLine:    fmt.Sprintf("**来源**：金十 %s · **时点**：%s", in.Kind, at.Format("01-02 15:04")),
		BodyLines:   bodyLines,
		RiskNote:    impact.RiskNote,
		Footer:      fmt.Sprintf("金十 7x24 增量哨兵 · 优先级 %s", priority),
	}
	if s.notifier != nil {
		if _, err := s.notifier.EnqueueSignal(ctx, sig, spec, dedupKey, at.Add(30*time.Minute)); err != nil {
			slog.Warn("登记金十实时预警失败", "key", dedupKey, "error", err)
		}
		return
	}
	sig.ID = hashNotificationID(dedupKey)
	_, _ = s.db.EnqueueProactiveSignal(ctx, sig, nil)
}

func matchJin10Story(text string, holdingNames, watchNames []string) (matched bool, directHolding bool) {
	if text == "" {
		return false, false
	}
	for _, name := range holdingNames {
		if name != "" && strings.Contains(text, name) {
			return true, true
		}
	}
	for _, name := range watchNames {
		if name != "" && strings.Contains(text, name) {
			return true, false
		}
	}
	for _, kw := range jin10MacroKeywords {
		if strings.Contains(text, kw) {
			return true, false
		}
	}
	return false, false
}

func matchHighImpactCalendar(ev jin10.Event) bool {
	star, ok := parseFloatValue(ev.Star)
	if !ok || star < 4 {
		return false
	}
	actual := strings.TrimSpace(fmt.Sprint(ev.Actual))
	return ev.Actual != nil && actual != "" && actual != "<nil>" && actual != "--"
}

func parseFloatValue(v any) (float64, bool) {
	switch val := v.(type) {
	case float64:
		return val, true
	case int:
		return float64(val), true
	case string:
		cleaned := strings.TrimSpace(strings.TrimSuffix(val, "%"))
		f, err := strconv.ParseFloat(cleaned, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// inQuietHours 判断当前 HH:MM 是否落入支持跨午夜的免打扰时段。
func inQuietHours(clock, start, end string) bool {
	if start == "" || end == "" || start == end {
		return false
	}
	if start < end {
		return clock >= start && clock < end
	}
	return clock >= start || clock < end
}

func trimTitle(s string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "…"
}
