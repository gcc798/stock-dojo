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
	"stock-dojo/internal/utils"
)

// SaveReview 持久化完整报告，并原子登记本轮数据齐全的正式入选机会。
func (n *FeishuNotifier) SaveReview(ctx context.Context, rec knowledge.RadarReportRecord, report *radar.Report) error {
	now := n.now()
	var rows []store.RadarNotification
	if report.MasterID == n.cfg.MasterID && notificationEligible(report, now, n.cfg.SnapshotMaxAgeSeconds) {
		captured, _ := time.ParseInLocation("2006-01-02 15:04:05", report.CapturedAt, now.Location())
		expires := minTime(captured.Add(time.Duration(n.cfg.SnapshotMaxAgeSeconds)*time.Second),
			now.Add(time.Duration(n.cfg.Feishu.RetryWindowSeconds)*time.Second))
		for _, card := range report.Candidates {
			if !eligibleCard(report, card) {
				continue
			}
			key := strings.Join([]string{report.TradeDate, report.MasterID, card.Code, n.recipient}, "/")
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:32]
			message := fmt.Sprintf("%s · 今日精选机会\n%s %s\n行情时点 %s\n观察理由 %s", report.MasterName, card.Code, card.Name, report.CapturedAt, card.Verdict.Thesis)
			if card.Verdict.RiskNote != "" {
				message += "\n风险 " + card.Verdict.RiskNote
			}
			message += "\n看板 " + n.cfg.Feishu.DashboardURL
			rows = append(rows, store.RadarNotification{ID: id, TradeDate: report.TradeDate, MasterID: report.MasterID,
				Code: card.Code, Recipient: n.recipient, Message: message, ExpiresNS: expires.UnixNano()})
		}
	}
	return n.db.SaveRadarReview(ctx, rec, rows)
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

// Status 提供发送冷却截止时间、最近错误和当前待发数量。
func (n *FeishuNotifier) Status(ctx context.Context) map[string]any {
	n.mu.Lock()
	lastError := n.lastError
	n.mu.Unlock()
	status := map[string]any{"last_error": lastError}
	if until := n.breaker.OpenUntil(); !until.IsZero() {
		status["blocked_until"] = until
	}
	if count, err := n.db.CountPendingRadarNotifications(ctx, n.recipient); err == nil {
		status["pending"] = count
	}
	if sent, err := n.db.LastRadarNotificationSent(ctx, n.recipient); err == nil && !sent.IsZero() {
		status["last_sent_at"] = sent
	}
	return status
}

// dispatch 再次检查最新报告中的有效机会，同一条记录沿用相同的请求去重标识。
func (n *FeishuNotifier) dispatch(ctx context.Context, now time.Time) error {
	rows, err := n.db.RadarNotificationsDue(ctx, n.recipient, now)
	if err != nil {
		return err
	}
	for _, row := range rows {
		rec, err := n.db.LatestRadarReport(ctx, row.MasterID)
		if err != nil {
			return err
		}
		var latest radar.Report
		if json.Unmarshal([]byte(rec.ReportJSON), &latest) != nil {
			return errors.New("无法解析飞书待发记录对应的看板")
		}
		// 快刷继承最近一次已完成的同日模型研判，发送前仍以最新快照复核。
		latest.Mode = "ai"
		current := n.now()
		state := "expired"
		next := current
		if row.TradeDate == latest.TradeDate && current.UnixNano() < row.ExpiresNS &&
			notificationEligible(&latest, current, n.cfg.SnapshotMaxAgeSeconds) &&
			slices.ContainsFunc(latest.Candidates, func(card radar.CandidateCard) bool { return card.Code == row.Code && eligibleCard(&latest, card) }) {
			err := n.send(ctx, row)
			if errors.Is(err, utils.ErrCircuitOpen) || ctx.Err() != nil {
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
		if err := n.db.UpdateRadarNotification(ctx, row.ID, state, next); err != nil {
			return err
		}
	}
	return nil
}
