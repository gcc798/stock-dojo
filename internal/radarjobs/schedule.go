package radarjobs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
)

const (
	// scheduleResolution 后台检查到期任务的时钟分辨率
	scheduleResolution = time.Second
	// calendarRetry 交易日历未确认时的重查间隔
	calendarRetry = 30 * time.Second
	// calendarTimeout 单次日历查询的超时上限
	calendarTimeout = 8 * time.Second
	// poolSyncRetry 盘后三日票池同步失败后的重试间隔
	poolSyncRetry = 30 * time.Second
	// poolSyncWindow 从配置时点起允许补跑盘后票池的窗口
	poolSyncWindow = 30 * time.Minute
)

// Start 根据交易日及配置提交后台任务与启动/唤醒有界补录；返回停止并等待调度循环的函数。
func (m *Manager) Start(cfg Config, marketClient *market.Client, deps CatchupDeps) func() {
	if !cfg.Enabled && !cfg.CatchupOnStart {
		return func() {}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.schedule(ctx, cfg, marketClient, deps)
	}()
	return func() {
		cancel()
		<-done
	}
}

// schedule 在每个有效时间片最多提交一次，休市和未确认交易日均跳过，并在启动与休眠唤醒时执行有界补录。
func (m *Manager) schedule(ctx context.Context, cfg Config, client *market.Client, deps CatchupDeps) {
	var catchupCheckedDate string
	if cfg.CatchupOnStart {
		timer := time.NewTimer(startupCatchupDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		catchupCheckedDate = m.runCatchup(ctx, cfg, client, deps, market.ShanghaiNow())
	}

	ticker := time.NewTicker(scheduleResolution)
	defer ticker.Stop()
	var confirmedDate, activeDate string
	seen := make(map[string]bool)
	var nextCalendarCheck, nextPoolAttempt time.Time
	lastTick := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		wallNow := time.Now()
		wokeFromSleep := wallNow.Sub(lastTick) > wakeJumpThreshold
		lastTick = wallNow

		now := market.ShanghaiNow()
		date := now.Format(time.DateOnly)
		rolledDay := activeDate != "" && activeDate != date
		if activeDate != date {
			clear(seen)
			nextPoolAttempt = time.Time{}
			activeDate = date
		}
		if cfg.CatchupOnStart && (wokeFromSleep || (rolledDay && catchupCheckedDate < date)) {
			if aligned := m.runCatchup(ctx, cfg, client, deps, now); aligned != "" {
				catchupCheckedDate = aligned
			}
			// 补录耗时不计入休眠跳变阈值，避免刚补完又被误判为休眠唤醒。
			lastTick = time.Now()
		}
		if !cfg.Enabled {
			continue
		}
		if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
			continue
		}
		collectInterval := time.Duration(cfg.CollectIntervalSeconds) * time.Second
		collect := dueSlot(now, cfg.CollectAt, cfg.CollectWindows, collectInterval)
		review := dueSlot(now, cfg.ReviewAt, []Window{{Start: "09:30", End: "11:30"}, {Start: "13:00", End: "15:00"}}, time.Duration(cfg.ReviewIntervalMinutes)*time.Minute)
		shouldCollect := collect != "" && !seen["collect/"+collect]
		shouldReview := review != "" && !seen["review/"+review]
		shouldSyncPool := deps.SyncPools != nil && poolSyncDue(now, cfg.PoolSyncAt, nextPoolAttempt, seen["sync_pool"])
		shouldAuctionBrief := deps.Notifier != nil && briefSlotDue(now, cfg.Proactive.AuctionBriefAt, 6*time.Minute, seen["auction_brief"])
		poolReadyForClose := deps.SyncPools == nil || seen["sync_pool"] || now.Format("15:04") >= "15:35"
		shouldCloseReview := deps.Notifier != nil && poolReadyForClose && briefSlotDue(now, cfg.Proactive.CloseReviewAt, 40*time.Minute, seen["close_review"])
		if !shouldCollect && !shouldReview && !shouldSyncPool && !shouldAuctionBrief && !shouldCloseReview {
			continue
		}
		if confirmedDate != date {
			if now.Before(nextCalendarCheck) {
				continue
			}
			calendarCtx, cancel := context.WithTimeout(ctx, calendarTimeout)
			dates := client.FetchPoolTradingDates(calendarCtx)
			cancel()
			nextCalendarCheck = now.Add(calendarRetry)
			m.mu.Lock()
			m.calendar = "当前交易日未确认"
			if slices.Contains(dates, date) {
				confirmedDate = date
				m.calendar = ""
			}
			m.mu.Unlock()
			if confirmedDate != date {
				continue
			}
			if market.ShanghaiNow().Format("15:04") != now.Format("15:04") {
				continue
			}
		}
		mode := "fast"
		if shouldReview {
			mode = "ai"
		}
		if shouldCollect || shouldReview {
			admission := m.submitScheduled(radar.RefreshRequest{MasterID: cfg.MasterID, Mode: mode}, shouldCollect)
			if admission == scheduledStopped {
				return
			}
			recordScheduledSlots(seen, admission, collect, review, dueSlot(now, nil, cfg.CollectWindows, collectInterval), shouldCollect, shouldReview)
		}
		if shouldSyncPool {
			syncCtx, cancel := context.WithTimeout(ctx, 100*time.Second)
			err := deps.SyncPools(syncCtx)
			cancel()
			seen["sync_pool"] = err == nil
			nextPoolAttempt = market.ShanghaiNow().Add(poolSyncRetry)
			if err != nil && ctx.Err() == nil {
				slog.Warn("盘后三日票池同步失败，保留上次成功数据", "error", err)
			} else if err == nil && m.svc != nil {
				evalCtx, evalCancel := context.WithTimeout(ctx, 30*time.Second)
				completed, unable, evalErr := m.svc.EvaluatePendingOutcomes(evalCtx)
				evalCancel()
				if evalErr != nil {
					slog.Warn("盘后决策信号后验对账失败", "error", evalErr)
				} else if completed > 0 || unable > 0 {
					slog.Info("盘后决策信号后验对账完成", "completed", completed, "unable", unable)
				}
			}
		}
		if shouldAuctionBrief {
			if m.runSessionBrief(ctx, cfg, deps.Notifier, "auction", now) {
				seen["auction_brief"] = true
			}
		}
		if shouldCloseReview {
			if m.runSessionBrief(ctx, cfg, deps.Notifier, "close", now) {
				seen["close_review"] = true
			}
		}
	}
}

func recordScheduledSlots(seen map[string]bool, admission scheduledAdmission, collect, review, interval string, shouldCollect, shouldReview bool) {
	if admission != scheduledStarted && admission != scheduledMerged {
		return
	}
	if shouldReview {
		seen["review/"+review] = true
	}
	if shouldCollect {
		seen["collect/"+collect] = true
		if interval != "" {
			seen["collect/"+interval] = true
		}
	}
}

// poolSyncDue 允许进程在当日盘后窗口内补跑，跨日后由新交易日重新确认。
func poolSyncDue(now time.Time, at string, nextAttempt time.Time, completed bool) bool {
	start, err := time.ParseInLocation("2006-01-02 15:04", now.Format(time.DateOnly)+" "+at, now.Location())
	return err == nil && !completed && !now.Before(nextAttempt) &&
		!now.Before(start) && now.Before(start.Add(poolSyncWindow))
}

func dueSlot(now time.Time, fixed []string, windows []Window, interval time.Duration) string {
	clock := now.Format("15:04")
	if slices.Contains(fixed, clock) {
		return now.Format(time.DateOnly) + " " + clock
	}
	if interval <= 0 {
		return ""
	}
	for _, window := range windows {
		if clock < window.Start || clock >= window.End {
			continue
		}
		start, _ := time.ParseInLocation("2006-01-02 15:04", now.Format(time.DateOnly)+" "+window.Start, now.Location())
		return fmt.Sprintf("%s/%d", start.Format("2006-01-02 15:04"), now.Sub(start)/interval)
	}
	return ""
}
