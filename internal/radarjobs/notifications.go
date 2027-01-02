package radarjobs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
	"stock-dojo/internal/infra"
)

// SaveReview 持久化完整报告，并原子登记本轮数据齐全的正式入选机会与审计信号。
func (n *FeishuNotifier) SaveReview(ctx context.Context, rec knowledge.RadarReportRecord, report *radar.Report) error {
	now := n.now()
	var rows []store.ProactiveNotification
	var signals []store.TradingSignal
	if report.MasterID == n.cfg.MasterID && notificationEligible(report, now, n.cfg.SnapshotMaxAgeSeconds) {
		captured, _ := time.ParseInLocation("2006-01-02 15:04:05", report.CapturedAt, now.Location())
		expires := minTime(captured.Add(time.Duration(n.cfg.SnapshotMaxAgeSeconds)*time.Second),
			now.Add(time.Duration(n.cfg.Feishu.RetryWindowSeconds)*time.Second))
		for _, card := range report.Candidates {
			if !eligibleCard(report, card) {
				continue
			}
			dedupKey := strings.Join([]string{EventFocusBuild, report.TradeDate, report.MasterID, card.Code, n.recipient}, "/")
			id := hashNotificationID(dedupKey)
			spec := FeishuCardSpec{
				EventType:   EventFocusBuild,
				Action:      ActionBuild,
				Priority:    PriorityP0,
				HeaderTitle: fmt.Sprintf("【%s】%s · %s %s", ActionLabel(ActionBuild), report.MasterName, card.Code, card.Name),
				MetaLine:    fmt.Sprintf("**现价**：%.2f（%+.2f%%） · **行情时点**：%s", card.Price, card.PctChg, report.CapturedAt),
				BodyLines: []string{
					"**观察理由**：" + card.Verdict.Thesis,
				},
				RiskNote:     card.Verdict.RiskNote,
				Footer:       fmt.Sprintf("实战看板精选机会 · 优先级 %s", PriorityP0),
				DashboardURL: n.cfg.Feishu.DashboardURL,
			}
			cardJSON, err := BuildFeishuCard(spec)
			if err != nil {
				cardJSON = ""
			}
			msgType := "interactive"
			if cardJSON == "" {
				msgType = "text"
			}
			rows = append(rows, store.ProactiveNotification{
				ID: id, DedupKey: dedupKey, EventType: EventFocusBuild, Action: ActionBuild, Priority: PriorityP0,
				TradeDate: report.TradeDate, MasterID: report.MasterID, Code: card.Code, Recipient: n.recipient,
				MsgType: msgType, Message: BuildPlainFallbackMessage(spec), CardJSON: cardJSON,
				ExpiresNS: expires.UnixNano(), CreatedNS: now.UnixNano(),
			})
			signals = append(signals, store.TradingSignal{
				ID: id, TradeDate: report.TradeDate, EventType: EventFocusBuild, Action: ActionBuild, Priority: PriorityP0,
				MasterID: report.MasterID, Code: card.Code, Name: card.Name, Price: card.Price,
				Title: spec.HeaderTitle, Summary: card.Verdict.Thesis, Reason: card.Verdict.Thesis,
				RiskNote: card.Verdict.RiskNote, GuardStatus: "passed", NotificationID: id, CreatedNS: now.UnixNano(),
			})
		}
	}
	return n.db.SaveRadarReviewWithSignals(ctx, rec, signals, rows)
}

// EnqueueSignal 记录一条主动交易信号，并在优先级为 P0/P1 且未拦截时入队飞书交互卡片。
func (n *FeishuNotifier) EnqueueSignal(ctx context.Context, sig store.TradingSignal, spec FeishuCardSpec, dedupKey string, expiresAt time.Time) (bool, error) {
	if n == nil || n.db == nil {
		return false, nil
	}
	now := n.now()
	if sig.CreatedNS <= 0 {
		sig.CreatedNS = now.UnixNano()
	}
	if sig.GuardStatus == "" {
		sig.GuardStatus = "passed"
	}
	fullKey := strings.TrimSpace(dedupKey)
	if fullKey == "" {
		fullKey = strings.Join([]string{sig.EventType, sig.TradeDate, sig.MasterID, sig.Code, sig.Action, n.recipient}, "/")
	} else if !strings.Contains(fullKey, n.recipient) {
		fullKey += "/" + n.recipient
	}
	id := hashNotificationID(fullKey)
	if sig.ID == "" {
		sig.ID = id
	}

	var row *store.ProactiveNotification
	shouldPush := (sig.Priority == PriorityP0 || sig.Priority == PriorityP1) && sig.GuardStatus != "blocked"
	if shouldPush && n.recipient != "" {
		if spec.DashboardURL == "" {
			spec.DashboardURL = n.cfg.Feishu.DashboardURL
		}
		cardJSON, err := BuildFeishuCard(spec)
		if err != nil {
			cardJSON = ""
		}
		msgType := "interactive"
		if cardJSON == "" {
			msgType = "text"
		}
		if expiresAt.IsZero() {
			expiresAt = now.Add(time.Duration(n.cfg.Feishu.RetryWindowSeconds) * time.Second)
		}
		sig.NotificationID = id
		row = &store.ProactiveNotification{
			ID: id, DedupKey: fullKey, EventType: sig.EventType, Action: sig.Action, Priority: sig.Priority,
			TradeDate: sig.TradeDate, MasterID: sig.MasterID, Code: sig.Code, Recipient: n.recipient,
			MsgType: msgType, Message: BuildPlainFallbackMessage(spec), CardJSON: cardJSON,
			ExpiresNS: expiresAt.UnixNano(), CreatedNS: now.UnixNano(),
		}
	}
	return n.db.EnqueueProactiveSignal(ctx, sig, row)
}

func hashNotificationID(key string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:32]
}

func minTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

func notificationEligible(report *radar.Report, now time.Time, maxAgeSeconds int) bool {
	if report.Mode != "ai" || report.TradeDate != now.Format(time.DateOnly) || report.SessionState != "盘中实时" ||
		!inSession(now.Format("15:04")) || report.MarketView == nil || report.MarketView.Fallback ||
		report.MarketView.NoBuyMode || report.MarketView.EvaluatedAt == "" || report.Breadth == nil ||
		report.Breadth.TradeDate != report.TradeDate || len(report.Indices) == 0 || len(report.FocusCodes) == 0 {
		return false
	}
	captured, err := time.ParseInLocation("2006-01-02 15:04:05", report.CapturedAt, now.Location())
	return err == nil && !now.Before(captured) && now.Sub(captured) < time.Duration(maxAgeSeconds)*time.Second
}

func eligibleCard(report *radar.Report, card radar.CandidateCard) bool {
	return slices.Contains(report.FocusCodes, card.Code) && card.Price > 0 &&
		card.Verdict != nil && card.Verdict.Verdict == "focus" && strings.TrimSpace(card.Verdict.Thesis) != "" &&
		card.Intraday != nil && card.Intraday.TradeDate == report.TradeDate && card.Intraday.PointsCount > 0
}

// Start 启动单消费者并返回停止函数；服务器关闭时等待在途发送。
func (n *FeishuNotifier) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(feishuPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := n.dispatch(ctx, n.now()); err != nil && ctx.Err() == nil {
					slog.Warn("读取或更新飞书待发队列失败", "error", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// Status 提供发送冷却截止时间、最近错误、当前待发数量与近期主动信号。
func (n *FeishuNotifier) Status(ctx context.Context) map[string]any {
	n.mu.Lock()
	lastError := n.lastError
	n.mu.Unlock()
	status := map[string]any{"last_error": lastError}
	if until := n.breaker.OpenUntil(); !until.IsZero() {
		status["blocked_until"] = until
	}
	if count, err := n.db.CountPendingProactiveNotifications(ctx, n.recipient); err == nil {
		status["pending"] = count
	}
	if sent, err := n.db.LastProactiveNotificationSent(ctx, n.recipient); err == nil && !sent.IsZero() {
		status["last_sent_at"] = sent
	}
	if signals, err := n.db.RecentTradingSignals(ctx, 20); err == nil && len(signals) > 0 {
		status["recent_signals"] = signals
	}
	return status
}

// dispatch 按事件类型复核有效机会，同一条记录沿用相同的请求去重标识。
func (n *FeishuNotifier) dispatch(ctx context.Context, now time.Time) error {
	rows, err := n.db.ProactiveNotificationsDue(ctx, n.recipient, now)
	if err != nil {
		return err
	}
	for _, row := range rows {
		current := n.now()
		valid, err := n.verifyBeforeSend(ctx, row, current)
		if err != nil {
			return err
		}
		state := "expired"
		next := current
		if valid {
			err := n.send(ctx, row)
			if errors.Is(err, infra.ErrCircuitOpen) || ctx.Err() != nil {
				return nil
			}
			state = "sent"
			n.mu.Lock()
			n.lastError = ""
			if err != nil {
				n.lastError = err.Error()
				state = "failed"
				if retryable, delay := feishuFailure(err); retryable {
					next = current.Add(max(delay, 10*time.Second*time.Duration(1<<min(row.Attempts, 4))))
					state = "pending"
				}
			}
			n.mu.Unlock()
		}
		if err := n.db.UpdateProactiveNotification(ctx, row.ID, state, next); err != nil {
			return err
		}
	}
	return nil
}

// verifyBeforeSend 在真正发起飞书 HTTP 请求前按事件类型复核时效性与机会有效性。
func (n *FeishuNotifier) verifyBeforeSend(ctx context.Context, row store.ProactiveNotification, current time.Time) (bool, error) {
	if current.UnixNano() >= row.ExpiresNS {
		return false, nil
	}
	if row.EventType != EventFocusBuild {
		return true, nil
	}
	rec, err := n.db.LatestRadarReport(ctx, row.MasterID)
	if err != nil {
		return false, err
	}
	var latest radar.Report
	if json.Unmarshal([]byte(rec.ReportJSON), &latest) != nil {
		return false, errors.New("无法解析飞书待发记录对应的看板")
	}
	// 快刷继承最近一次已完成的同日模型研判，发送前仍以最新快照复核。
	latest.Mode = "ai"
	if row.TradeDate != latest.TradeDate || !notificationEligible(&latest, current, n.cfg.SnapshotMaxAgeSeconds) {
		return false, nil
	}
	return slices.ContainsFunc(latest.Candidates, func(card radar.CandidateCard) bool {
		return card.Code == row.Code && eligibleCard(&latest, card)
	}), nil
}
