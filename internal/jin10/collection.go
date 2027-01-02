package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"stock-dojo/internal/market"
)

// Start 启动独立后台采集，停止时等待在途操作并释放 MCP 会话。
func (s *Service) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var flashAt, quoteAt, calendarAt time.Time
		for {
			now := market.ShanghaiNow()
			clock := now.Format("15:04")
			watch := clock >= "08:45" && clock < "15:10"
			flashEvery := s.cfg.SlowFlashSeconds
			if watch {
				flashEvery = s.cfg.FastFlashSeconds
			}
			if now.Sub(flashAt) >= time.Duration(flashEvery)*time.Second {
				flashAt = now
				s.refresh(ctx, "flash", now)
			}
			if weekDay := now.Weekday(); watch && weekDay != time.Saturday && weekDay != time.Sunday && now.Sub(quoteAt) >= time.Duration(s.cfg.QuoteSeconds)*time.Second {
				quoteAt = now
				s.refresh(ctx, "quotes", now)
			}
			if now.Sub(calendarAt) >= time.Duration(s.cfg.CalendarSeconds)*time.Second {
				calendarAt = now
				s.refresh(ctx, "calendar", now)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
		s.onDemand.StopAndWait()
		_ = s.client.Close()
	}
}

// SetOnPublish 注册金十增量发布回调，在快讯、日历或外围报价成功落库后触发主动哨兵初筛。
func (s *Service) SetOnPublish(fn func(context.Context, string, any, time.Time)) {
	if s != nil {
		s.onPublish = fn
	}
}

func (s *Service) refresh(ctx context.Context, kind string, now time.Time) {
	var rows any
	var notifyPayload any
	var err error
	switch kind {
	case "flash":
		var all, fresh []Story
		all, fresh, err = s.collectFlash(ctx)
		rows = all
		if len(fresh) > 0 {
			notifyPayload = fresh
		}
	case "quotes":
		var quotes []Quote
		quotes, err = s.collectQuotes(ctx, now)
		rows = quotes
		if len(quotes) > 0 {
			notifyPayload = quotes
		}
	case "calendar":
		var rawCal json.RawMessage
		rawCal, err = s.client.call(ctx, "list_calendar", map[string]any{}, true)
		rows = rawCal
		if err == nil {
			var page Page[Event]
			if json.Unmarshal(rawCal, &page) == nil && len(page.Items) > 0 {
				notifyPayload = page.Items
			} else {
				var list []Event
				if json.Unmarshal(rawCal, &list) == nil && len(list) > 0 {
					notifyPayload = list
				}
			}
		}
	}
	if err == nil {
		var raw []byte
		raw, err = json.Marshal(rows)
		if err == nil {
			err = s.store.SaveExternalSnapshot(ctx, kind, raw, now.UnixNano())
		}
	}
	if err == nil && notifyPayload != nil && s.onPublish != nil {
		s.onPublish(ctx, kind, notifyPayload, now)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("更新金十数据失败，保留上次快照", "kind", kind, "error", err)
	}
}

func (s *Service) collectFlash(ctx context.Context) ([]Story, []Story, error) {
	var previous []Story
	raw, _, err := s.store.ReadExternalSnapshot(ctx, "flash")
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &previous); err != nil {
			return nil, nil, err
		}
	}
	known := make(map[string]bool)
	for _, item := range previous {
		known[item.ID] = true
	}
	var fresh []Story
	cursor := ""
	for range 2 {
		args := map[string]any{}
		if cursor != "" {
			args["cursor"] = cursor
		}
		data, err := s.client.call(ctx, "list_flash", args, true)
		if err != nil {
			return nil, nil, err
		}
		var page Page[Story]
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, nil, err
		}
		overlap := false
		for _, item := range page.Items {
			if item.ID == "" {
				continue
			}
			if known[item.ID] {
				overlap = true
				continue
			}
			known[item.ID] = true
			item.Content = trimRunes(item.Content, 220)
			fresh = append(fresh, item)
		}
		if overlap || !page.HasMore || page.NextCursor == "" || page.NextCursor == cursor {
			break
		}
		cursor = page.NextCursor
	}
	all := append(fresh, previous...)
	return all[:min(100, len(all))], fresh, nil
}

func (s *Service) collectQuotes(ctx context.Context, now time.Time) ([]Quote, error) {
	var previous []Quote
	if raw, ns, err := s.store.ReadExternalSnapshot(ctx, "quotes"); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &previous)
		for i := range previous {
			if previous[i].CapturedAt.IsZero() && ns > 0 {
				previous[i].CapturedAt = time.Unix(0, ns).In(now.Location())
			}
		}
	}
	quotes := make([]Quote, 0, len(s.cfg.QuoteCodes))
	var firstErr error
	var successes int
	for _, code := range s.cfg.QuoteCodes {
		raw, err := s.client.call(ctx, "get_quote", map[string]any{"code": code}, true)
		var quote Quote
		if err == nil {
			err = json.Unmarshal(raw, &quote)
		}
		if err != nil || quote.Code != code || quote.Last == nil {
			if firstErr == nil {
				firstErr = errors.New("金十白名单报价未全部更新")
			}
			if i := slices.IndexFunc(previous, func(q Quote) bool { return q.Code == code }); i >= 0 {
				quotes = append(quotes, previous[i])
			}
			continue
		}
		successes++
		quote.CapturedAt = now
		quotes = append(quotes, quote)
		if s.history != nil {
			if err := s.history(ctx, code, parseEventTime(quote.Time), raw); err != nil {
				slog.Warn("保存金十历史报价失败", "code", code, "error", err)
			}
		}
	}
	if successes == 0 && firstErr != nil {
		return nil, firstErr
	}
	return quotes, nil
}

func trimRunes(text string, maxSize int) string {
	runes := []rune(text)
	return string(runes[:min(len(runes), maxSize)])
}
