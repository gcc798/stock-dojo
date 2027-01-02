package radarjobs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
)

// HoldingWatcher 在连续交易时段以高频轻量报价盯住持仓与重点观察标的，命中规则哨兵后唤醒专项操作决策。
type HoldingWatcher struct {
	now          func() time.Time
	cfg          Config
	db           *store.Store
	marketClient *market.Client
	radarSvc     *radar.Service
	notifier     *FeishuNotifier

	mu         sync.Mutex
	trackDate  string
	dayHigh    map[string]float64
	wasLimitUp map[string]bool
}

// NewHoldingWatcher 构造盘中持仓与重点自选盯盘哨兵。
func NewHoldingWatcher(cfg Config, db *store.Store, marketClient *market.Client, radarSvc *radar.Service, notifier *FeishuNotifier) *HoldingWatcher {
	return &HoldingWatcher{
		now:          market.ShanghaiNow,
		cfg:          cfg,
		db:           db,
		marketClient: marketClient,
		radarSvc:     radarSvc,
		notifier:     notifier,
		dayHigh:      make(map[string]float64),
		wasLimitUp:   make(map[string]bool),
	}
}

// Start 启动盘中轻量盯盘循环并返回停止函数。
func (w *HoldingWatcher) Start(ctx context.Context) func() {
	if w == nil || !w.cfg.Enabled || w.db == nil || w.marketClient == nil || w.radarSvc == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	interval := time.Duration(w.cfg.Proactive.HoldingPollSeconds) * time.Second
	if interval < 10*time.Second {
		interval = 20 * time.Second
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := w.now()
				if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday || !inSession(now.Format("15:04")) {
					continue
				}
				w.PollOnce(ctx, now)
			}
		}
	}()
	return func() { cancel(); <-done }
}

// PollOnce 执行单轮持仓与重点自选扫描；仅对命中零 Token 规则哨兵的标的调用专项决策。
func (w *HoldingWatcher) PollOnce(ctx context.Context, now time.Time) {
	// 1：加载自选股列表与逐笔交易，确定盯盘集合（最多取前 12 只以控制轻量报价开销）。
	watchList, err := w.db.ListWatchlist(ctx)
	if err != nil || len(watchList) == 0 {
		return
	}
	if len(watchList) > 12 {
		watchList = watchList[:12]
	}
	codes := make([]string, 0, len(watchList))
	for _, item := range watchList {
		codes = append(codes, item.Code)
	}
	quoteCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	quotes, err := w.marketClient.QueryQuotes(quoteCtx, codes, false)
	cancel()
	if err != nil || len(quotes) == 0 {
		return
	}

	tradeDate := now.Format(time.DateOnly)
	account, _ := w.db.GetAccountProfile(ctx)
	allTrades, _ := w.db.ListPositionTrades(ctx, "")
	tradesByCode := make(map[string][]portfolio.PositionTrade)
	for _, tr := range allTrades {
		tradesByCode[tr.Code] = append(tradesByCode[tr.Code], tr)
	}

	// 读取当前大师最新大盘定调，用于判断是否处于观望模式。
	marketNoBuy := false
	marketSummary := ""
	snapshotStale := false
	if latest, err := w.radarSvc.LatestReport(ctx, w.cfg.MasterID); err == nil && latest != nil {
		if latest.MarketView != nil {
			marketNoBuy = latest.MarketView.NoBuyMode
			marketSummary = latest.MarketView.Summary
		}
		snapshotStale = !latest.IsCurrent(now, time.Duration(w.cfg.SnapshotMaxAgeSeconds)*time.Second, true)
	}

	// 2：逐只执行零 Token 哨兵检测，仅对命中者触发轻量 LLM 决策与飞书入队。
	for _, item := range watchList {
		quote, ok := quotes[item.Code]
		if !ok || quote.Price <= 0 {
			continue
		}
		prevClose := quote.PrevClose
		if prevClose <= 0 && quote.PctChg != -100 {
			prevClose = quote.Price / (1 + quote.PctChg/100)
		}
		pos := portfolio.ComputePositionSummary(item.Code, tradesByCode[item.Code], tradeDate, quote.Price, prevClose, account)
		isHolding := item.Status == "holding" || (pos != nil && pos.TotalShares > 0)
		costPrice := item.CostPrice
		profitPct := 0.0
		totalLots, availLots := 0, 0
		if pos != nil && pos.TotalShares > 0 {
			costPrice = pos.AvgCost
			profitPct = pos.UnrealizedPct
			totalLots = pos.TotalLots
			availLots = pos.AvailableLots
		} else if isHolding && costPrice > 0 {
			profitPct = (quote.Price - costPrice) / costPrice * 100
		}

		dayHigh, wasLimit := w.updateIntradayTrack(tradeDate, item.Code, quote.Price, quote.PctChg)
		triggerKind, triggerSummary, pullbackPct := evaluateHoldingSentinel(isHolding, quote.Price, quote.PctChg, profitPct, dayHigh, wasLimit, w.cfg.Proactive)
		if triggerKind == "" {
			continue
		}

		input := radar.ActionDecisionInput{
			TradeDate:       tradeDate,
			Code:            item.Code,
			Name:            firstNonEmpty(quote.Name, item.Name),
			Price:           quote.Price,
			PrevClose:       prevClose,
			PctChg:          quote.PctChg,
			DayHigh:         dayHigh,
			PullbackPct:     pullbackPct,
			IsHolding:       isHolding,
			CostPrice:       costPrice,
			ProfitPct:       profitPct,
			TotalLots:       totalLots,
			AvailableLots:   availLots,
			EntryNote:       item.EntryNote,
			TriggerKind:     triggerKind,
			TriggerSummary:  triggerSummary,
			MarketNoBuyMode: marketNoBuy,
			MarketSummary:   marketSummary,
			SnapshotStale:   snapshotStale,
		}
		w.handleTriggeredStock(ctx, input, now)
	}
}

func (w *HoldingWatcher) updateIntradayTrack(tradeDate, code string, price, pctChg float64) (float64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trackDate != tradeDate {
		clear(w.dayHigh)
		clear(w.wasLimitUp)
		w.trackDate = tradeDate
	}
	if price > w.dayHigh[code] {
		w.dayHigh[code] = price
	}
	if pctChg >= 9.5 {
		w.wasLimitUp[code] = true
	}
	return w.dayHigh[code], w.wasLimitUp[code]
}

// evaluateHoldingSentinel 执行零 Token 确定性盘中异动检测；未命中时返回空字符串。
func evaluateHoldingSentinel(isHolding bool, price, pctChg, profitPct, dayHigh float64, wasLimitUp bool, cfg ProactiveConfig) (kind, summary string, pullbackPct float64) {
	if dayHigh > 0 && price < dayHigh {
		pullbackPct = (dayHigh - price) / dayHigh * 100
	}
	if isHolding {
		if profitPct <= cfg.StopLossPct {
			return "stop_loss", fmt.Sprintf("持仓浮亏 %.2f%%，触及止损线（%.1f%%）", profitPct, cfg.StopLossPct), pullbackPct
		}
		if wasLimitUp && pctChg < 8.5 {
			return "broken_limit", fmt.Sprintf("盘中曾触及涨停后炸板回落至 %+.2f%%", pctChg), pullbackPct
		}
		if pullbackPct >= cfg.PullbackPct && pctChg < 9.5 {
			return "pullback", fmt.Sprintf("较日内高点 %.2f 回撤 %.2f%%（阈值 %.1f%%）", dayHigh, pullbackPct, cfg.PullbackPct), pullbackPct
		}
		if pctChg <= -5.5 {
			return "sharp_drop", fmt.Sprintf("盘中急跌至 %+.2f%%", pctChg), pullbackPct
		}
		if profitPct >= cfg.TakeProfitPct {
			return "take_profit", fmt.Sprintf("持仓浮盈达到 %+.2f%%，触及止盈提醒线（+%.1f%%）", profitPct, cfg.TakeProfitPct), pullbackPct
		}
		return "", "", pullbackPct
	}
	// 重点观察股：盘中强势拉升且贴近日内高点时提醒研判建仓机会。
	if pctChg >= 4.5 && pctChg < 9.2 && pullbackPct <= 1.5 {
		return "breakout", fmt.Sprintf("观察标的强势走高至 %+.2f%%，贴近日内高点", pctChg), pullbackPct
	}
	return "", "", pullbackPct
}

func (w *HoldingWatcher) handleTriggeredStock(ctx context.Context, in radar.ActionDecisionInput, now time.Time) {
	decision, err := w.radarSvc.DecideStockAction(ctx, w.cfg.MasterID, in)
	if err != nil || decision == nil || decision.Action == "HOLD" {
		return
	}

	// 冷却期内同一标的同方向动作跳过（但动作升级如 REDUCE -> CLEAR 会因为 action 不同而放行）。
	cooldown := time.Duration(w.cfg.Proactive.ActionCooldownSeconds) * time.Second
	if recent, err := w.db.HasRecentTradingSignal(ctx, in.TradeDate, EventHoldingAction, in.Code, decision.Action, now.Add(-cooldown)); err == nil && recent {
		return
	}

	priority := PriorityP0
	if decision.Action == ActionHoldAlert {
		priority = PriorityP1
	}
	headerTitle := fmt.Sprintf("【%s】%s %s", ActionLabel(decision.Action), in.Code, in.Name)
	metaLine := fmt.Sprintf("**现价**：%.2f（%+.2f%%）", in.Price, in.PctChg)
	if in.IsHolding {
		metaLine += fmt.Sprintf(" · **持仓盈亏**：%+.2f%% · **T+1可用**：%d/%d手", in.ProfitPct, in.AvailableLots, in.TotalLots)
	}
	bodyLines := []string{
		"**触发信号**：" + in.TriggerSummary,
		"**操作依据**：" + decision.Reason,
	}
	if strings.TrimSpace(decision.SuggestedPct) != "" {
		bodyLines = append(bodyLines, "**仓位建议**："+decision.SuggestedPct)
	}
	if decision.DefensePrice > 0 {
		bodyLines = append(bodyLines, fmt.Sprintf("**参考防守位**：%.2f", decision.DefensePrice))
	}
	riskNote := decision.RiskNote
	if decision.GuardReason != "" {
		if riskNote != "" {
			riskNote = decision.GuardReason + "；" + riskNote
		} else {
			riskNote = decision.GuardReason
		}
	}

	slot := now.Unix() / int64(max(w.cfg.Proactive.ActionCooldownSeconds, 60))
	dedupKey := fmt.Sprintf("%s/%s/%s/%s/%d", EventHoldingAction, in.TradeDate, in.Code, decision.Action, slot)
	sig := store.TradingSignal{
		TradeDate:   in.TradeDate,
		EventType:   EventHoldingAction,
		Action:      decision.Action,
		Priority:    priority,
		MasterID:    w.cfg.MasterID,
		Code:        in.Code,
		Name:        in.Name,
		Price:       in.Price,
		Title:       headerTitle,
		Summary:     decision.Reason,
		Reason:      in.TriggerSummary,
		RiskNote:    riskNote,
		GuardStatus: decision.GuardStatus,
		GuardReason: decision.GuardReason,
		CreatedNS:   now.UnixNano(),
	}
	spec := FeishuCardSpec{
		EventType:   EventHoldingAction,
		Action:      decision.Action,
		Priority:    priority,
		HeaderTitle: headerTitle,
		MetaLine:    metaLine,
		BodyLines:   bodyLines,
		RiskNote:    riskNote,
		Footer:      fmt.Sprintf("盘中持仓盯盘哨兵 · %s · 优先级 %s", now.Format("15:04:05"), priority),
	}

	if w.notifier != nil {
		expiresAt := now.Add(time.Duration(w.cfg.Feishu.RetryWindowSeconds) * time.Second)
		if _, err := w.notifier.EnqueueSignal(ctx, sig, spec, dedupKey, expiresAt); err != nil {
			slog.Warn("登记盘中操作指令通知失败", "code", in.Code, "action", decision.Action, "error", err)
		}
		return
	}
	// 无飞书推送器时仍写入信号审计表，便于看板实时查看。
	sig.ID = hashNotificationID(dedupKey)
	_, _ = w.db.EnqueueProactiveSignal(ctx, sig, nil)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
