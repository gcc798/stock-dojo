package infra

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunBatchOrderAndConcurrencyLimit(t *testing.T) {
	items := []int{1, 2, 3, 4, 5, 6, 7, 8}
	var current, peak atomic.Int32

	results, stats := RunBatch(
		WithRequestID(t.Context(), "r-test"),
		BatchOptions{Name: "test_limit", Workers: 3, Quiet: true},
		items,
		func(item int, _ int) string { return fmt.Sprintf("item-%d", item) },
		func(_ context.Context, item int) (int, error) {
			now := current.Add(1)
			for {
				prev := peak.Load()
				if now <= prev || peak.CompareAndSwap(prev, now) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			current.Add(-1)
			return item * 10, nil
		},
	)

	if stats.Total != len(items) || stats.Succeeded != len(items) || stats.Failed != 0 {
		t.Fatalf("批次统计异常: %+v", stats)
	}
	if peak.Load() > 3 {
		t.Fatalf("并发数超过限制: peak=%d", peak.Load())
	}
	for i, res := range results {
		if res.Err != nil || res.Value != items[i]*10 {
			t.Fatalf("结果未按输入保序: idx=%d res=%+v", i, res)
		}
	}
}

func TestRunBatchBestEffortAndPanicRecovery(t *testing.T) {
	errBoom := errors.New("boom")
	items := []string{"ok", "fail", "panic", "ok2"}

	results, stats := RunBatch(
		t.Context(),
		BatchOptions{Name: "test_recover", Workers: 2, Quiet: true},
		items,
		func(item string, _ int) string { return item },
		func(_ context.Context, item string) (string, error) {
			switch item {
			case "fail":
				return "", errBoom
			case "panic":
				panic("unexpected nil pointer")
			default:
				return "done:" + item, nil
			}
		},
	)

	if stats.Succeeded != 2 || stats.Failed != 2 {
		t.Fatalf("成功与失败计数异常: %+v", stats)
	}
	if results[0].Value != "done:ok" || results[3].Value != "done:ok2" {
		t.Fatalf("正常任务受异常任务污染: %+v", results)
	}
	if !errors.Is(results[1].Err, errBoom) {
		t.Fatalf("错误链丢失: %v", results[1].Err)
	}
	if results[2].Err == nil {
		t.Fatalf("panic 未转换为 error")
	}
}

func TestRunBatchFailFastCancelsRemaining(t *testing.T) {
	items := []int{0, 1, 2, 3, 4, 5}
	errStop := errors.New("fatal")

	results, stats := RunBatch(
		t.Context(),
		BatchOptions{Name: "test_failfast", Workers: 1, FailFast: true, Quiet: true},
		items,
		nil,
		func(_ context.Context, item int) (int, error) {
			if item == 1 {
				return 0, errStop
			}
			return item, nil
		},
	)

	if stats.Succeeded != 1 || stats.Failed != 5 {
		t.Fatalf("FailFast 未及时停止后续任务: %+v", stats)
	}
	if !errors.Is(results[1].Err, errStop) || !errors.Is(results[5].Err, context.Canceled) {
		t.Fatalf("FailFast 错误语义不符: r1=%v r5=%v", results[1].Err, results[5].Err)
	}
}

func TestMetricsRegistryAggregation(t *testing.T) {
	reg := NewMetricsRegistry()
	ctx := WithRequestID(t.Context(), "r-metrics")
	reg.Observe(ctx, CallObservation{Provider: "eastmoney", Endpoint: "zt_pool", StatusCode: 200, Duration: 100 * time.Millisecond})
	reg.Observe(ctx, CallObservation{Provider: "eastmoney", Endpoint: "zt_pool", StatusCode: 200, Duration: 300 * time.Millisecond, Cached: true})
	reg.Observe(ctx, CallObservation{Provider: "eastmoney", Endpoint: "zt_pool", StatusCode: 500, Duration: 500 * time.Millisecond, Err: errors.New("HTTP 500")})

	snap := reg.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("期望 1 条聚合指标，实际 %d", len(snap))
	}
	m := snap[0]
	if m.Calls != 3 || m.Failures != 1 || m.CacheHits != 1 || m.LastStatus != 500 || m.MaxMS < 500 {
		t.Fatalf("指标聚合结果异常: %+v", m)
	}
}
