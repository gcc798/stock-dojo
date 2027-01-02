package infra

import (
	"errors"
	"testing"
	"time"
)

func TestBreakerIgnoresStaleSuccessAndAllowsOneProbe(t *testing.T) {
	b := &Breaker{Config: BreakerConfig{Failures: 1, CooldownSeconds: 30}}
	now := time.Now()
	lateSuccess, err := b.Begin(now)
	if err != nil {
		t.Fatal(err)
	}
	failure, err := b.Begin(now)
	if err != nil {
		t.Fatal(err)
	}
	failure(true, 0)
	lateSuccess(false, 0)
	if _, err := b.Begin(now); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("旧请求的成功响应解除熔断: %v", err)
	}
	probeAt := b.OpenUntil().Add(time.Millisecond)
	probe, err := b.Begin(probeAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Begin(probeAt); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("半开状态允许了第二次探测: %v", err)
	}
	probe(false, 0)
	if _, err := b.Begin(probeAt); err != nil {
		t.Fatalf("探测成功后仍被熔断: %v", err)
	}
}
