package radarjobs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
)

const (
	scheduleResolution = time.Second
	calendarRetry      = 30 * time.Second
	calendarTimeout    = 8 * time.Second
)

// Start 根据交易日及配置提交后台任务；返回停止并等待调度循环的函数。
func (m *Manager) Start(cfg Config, marketClient *market.Client) func() {
	if !cfg.Enabled {
		return func() {}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.schedule(ctx, cfg, marketClient)
	}()
	return func() {
		cancel()
		<-done
	}
}

// schedule 在每个有效时间片最多提交一次，休市和未确认交易日均跳过。
func (m *Manager) schedule(ctx context.Context, cfg Config, client *market.Client) {
	ticker := time.NewTicker(scheduleResolution)
	defer ticker.Stop()
	var confirmedDate, activeDate string
	seen := make(map[string]bool)
	var nextCalendarCheck time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now := market.ShanghaiNow()
		if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
			continue
		}
		date := now.Format(time.DateOnly)
		if activeDate != date {
			clear(seen)
			activeDate = date
		}
		collectInterval := time.Duration(cfg.CollectIntervalSeconds) * time.Second
		collect := dueSlot(now, cfg.CollectAt, cfg.CollectWindows, collectInterval)
		review := dueSlot(now, cfg.ReviewAt, []Window{{Start: "09:30", End: "11:30"}, {Start: "13:00", End: "15:00"}}, time.Duration(cfg.ReviewIntervalMinutes)*time.Minute)
		shouldCollect := collect != "" && !seen["collect/"+collect]
		shouldReview := review != "" && !seen["review/"+review]
		if !shouldCollect && !shouldReview {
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
			seen["review/"+review] = true
		}
		if shouldCollect {
			seen["collect/"+collect] = true
			intervalSlot := dueSlot(now, nil, cfg.CollectWindows, collectInterval)
			if intervalSlot != "" {
				seen["collect/"+intervalSlot] = true
			}
		}
		m.submitScheduled(radar.RefreshRequest{MasterID: cfg.MasterID, Mode: mode}, shouldCollect)
	}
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
