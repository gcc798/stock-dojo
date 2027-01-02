package infra

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrCircuitOpen 表示依赖在冷却期或已有恢复探测。
var ErrCircuitOpen = errors.New("依赖熔断中")

// BreakerConfig 指定连续故障阈值和恢复探测的最短冷却秒数。
type BreakerConfig struct {
	Failures        int `json:"failures" yaml:"failures"`                 // 触发冷却所需的连续失败数
	CooldownSeconds int `json:"cooldown_seconds" yaml:"cooldown_seconds"` // 熔断后的基础冷却秒数
}

// Breaker 为一个上游维护失败计数及半开探测，零值可用作禁用熔断。
type Breaker struct {
	Config     BreakerConfig // 熔断阈值和冷却参数
	mu         sync.Mutex    // 保护熔断和试探的状态锁
	failures   int           // 当前累计的连续失败次数
	until      time.Time     // 禁止调用的截止时刻
	probing    bool          // 冷却后是否已有试探请求
	generation uint64        // 隔离过期请求结果的状态版本
}

// OpenUntil 返回依赖停止接收正常请求的截止时刻。
func (b *Breaker) OpenUntil() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.until
}

// Begin 允许一次请求并返回结果回调。旧请求的响应不能重置已开启的熔断。
func (b *Breaker) Begin(now time.Time) (func(bool, time.Duration), error) {
	if b == nil || b.Config.Failures <= 0 {
		return func(bool, time.Duration) {}, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(b.until) || b.probing {
		return nil, ErrCircuitOpen
	}
	probe := !b.until.IsZero()
	b.probing = probe
	generation := b.generation
	return func(failed bool, delay time.Duration) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if generation != b.generation {
			return
		}
		b.probing = false
		if !failed {
			b.until = time.Time{}
			b.failures = 0
			return
		}
		b.failures++
		if probe || delay > 0 || b.failures >= b.Config.Failures {
			b.generation++
			b.until = time.Now().Add(max(delay, time.Duration(b.Config.CooldownSeconds)*time.Second))
		}
	}, nil
}

// HTTPStatusError 保留上游状态和退避时间，错误文本省略响应内容。
type HTTPStatusError struct {
	Status     int           // 上游HTTP状态码
	RetryAfter time.Duration // 上游建议的重试等待时长
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("上游 HTTP %d", e.Status)
}

// StatusError 从一个非成功响应读取限流退避头。
func StatusError(res *http.Response) *HTTPStatusError {
	header := strings.TrimSpace(res.Header.Get("Retry-After"))
	var delay time.Duration
	if seconds, err := strconv.ParseInt(header, 10, 32); err == nil && seconds >= 0 {
		delay = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(header); err == nil {
		delay = max(0, time.Until(at))
	}
	return &HTTPStatusError{Status: res.StatusCode, RetryAfter: delay}
}

// ClassifyDependencyFailure 区分远端故障、取消请求和正常业务响应。
func ClassifyDependencyFailure(err error) (bool, time.Duration) {
	if err == nil || errors.Is(err, context.Canceled) {
		return false, 0
	}
	var status *HTTPStatusError
	if !errors.As(err, &status) {
		return true, 0
	}
	switch status.Status {
	case http.StatusTooManyRequests:
		return true, max(time.Second, status.RetryAfter)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired:
		return true, 15 * time.Minute
	default:
		return status.Status >= 500 || status.Status == http.StatusRequestTimeout, 0
	}
}
