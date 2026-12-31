package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"stock-dojo/internal/market"
)

// Snapshot 逐类读取最近成功版本，单个数据源发布失败时继续使用之前的快照。
func (s *Service) Snapshot(ctx context.Context) (Snapshot, error) {
	out := Snapshot{Captured: make(map[string]time.Time)}
	if s == nil {
		return out, nil
	}
	fields := []struct {
		kind   string // 该请求或证据分组的类别
		target any    // 用于解码该类快照的目标对象
		reset  func() // 读取该分组失败时清除不完整结果
	}{
		{"flash", &out.Flash, func() { out.Flash = nil }},
		{"quotes", &out.Quotes, func() { out.Quotes = nil }},
		{"calendar", &out.Calendar, func() { out.Calendar = nil }},
	}
	var readErrors []error
	for _, field := range fields {
		raw, ns, err := s.store.ReadExternalSnapshot(ctx, field.kind)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Unavailable = append(out.Unavailable, field.kind)
			readErrors = append(readErrors, fmt.Errorf("读取金十 %s 快照: %w", field.kind, err))
			continue
		}
		if len(raw) == 0 {
			continue
		}
		if err := json.Unmarshal(raw, field.target); err != nil {
			field.reset()
			out.Unavailable = append(out.Unavailable, field.kind)
			readErrors = append(readErrors, fmt.Errorf("解码金十 %s 快照: %w", field.kind, err))
			continue
		}
		out.Captured[field.kind] = time.Unix(0, ns).In(market.ShanghaiNow().Location())
	}
	if len(out.Captured) == 0 {
		return out, errors.Join(readErrors...)
	}
	return out, nil
}
