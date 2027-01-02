package infra

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// 第三方接口观测的默认慢响应告警阈值与滑动窗口样本容量。
const (
	// DefaultSlowCallThreshold 默认的第三方接口慢请求判定时长
	DefaultSlowCallThreshold = 800 * time.Millisecond
	// metricsWindowSize 滚动延迟统计保留的最近样本数
	metricsWindowSize = 128
)

// CallObservation 描述单次第三方接口或关键内部调用的耗时与结果元数据。
type CallObservation struct {
	Provider      string        // 调用方标识（如 eastmoney / tencent / deepseek / ollama / duckdb）
	Endpoint      string        // 逻辑接口名（如 zt_pool / batch_quote / intraday / hot_sectors）
	Target        string        // 可选目标对象（如 300750、batch=20）
	StatusCode    int           // HTTP 状态码（非 HTTP 调用可为 0）
	Bytes         int           // 响应体字节数
	Duration      time.Duration // 本次调用耗时
	Cached        bool          // 是否命中本地缓存（跳过网络）
	Fallback      bool          // 是否触发了备源切换
	Err           error         // 失败时的错误对象
	SlowThreshold time.Duration // 慢响应告警阈值；<=0 时使用 DefaultSlowCallThreshold
}

// EndpointMetric 是按 provider + endpoint 聚合的可观测统计快照，可直接序列化返回前端或落盘分析。
type EndpointMetric struct {
	Provider   string  `json:"provider"`             // 服务提供方
	Endpoint   string  `json:"endpoint"`             // 接口标识
	Calls      int64   `json:"calls"`                // 总调用次数
	Failures   int64   `json:"failures"`             // 失败次数
	CacheHits  int64   `json:"cache_hits"`           // 缓存命中次数
	Fallbacks  int64   `json:"fallbacks"`            // 备源切换次数
	AvgMS      float64 `json:"avg_ms"`               // 平均耗时（毫秒）
	P95MS      float64 `json:"p95_ms"`               // 最近窗口内 P95 耗时（毫秒）
	MaxMS      float64 `json:"max_ms"`               // 历史最大耗时（毫秒）
	LastStatus int     `json:"last_status"`          // 最近一次 HTTP 状态码
	LastError  string  `json:"last_error,omitempty"` // 最近一次失败错误信息
	LastAt     string  `json:"last_at"`              // 最近一次调用时间（HH:MM:SS）
}

type metricBucket struct {
	provider   string    // 指标所属的上游来源
	endpoint   string    // 指标对应的请求类型
	calls      int64     // 累计请求数
	failures   int64     // 失败请求数
	cacheHits  int64     // 缓存命中数
	fallbacks  int64     // 使用备源的次数
	totalMS    float64   // 累计请求耗时毫秒数
	maxMS      float64   // 最长请求耗时毫秒数
	lastStatus int       // 最近一次响应的HTTP状态码
	lastError  string    // 最近一次失败信息
	lastAt     time.Time // 最近一次观测时刻
	ring       []float64 // 固定容量滑动窗口，用于低开销计算近期 P95 耗时
	ringCursor int       // 下一个延迟样本的环形缓冲槽位
}

// MetricsRegistry 以并发安全方式聚合全部第三方接口与关键路径的调用耗时与成功率。
type MetricsRegistry struct {
	mu      sync.Mutex               // 保护所有来源的聚合统计
	buckets map[string]*metricBucket // 按来源及端点索引的统计桶
}

// NewMetricsRegistry 初始化第三方接口可观测指标注册表。
func NewMetricsRegistry() *MetricsRegistry {
	return &MetricsRegistry{buckets: map[string]*metricBucket{}}
}

// Observe 记录单次调用统计，并按失败、备源切换、慢响应与正常调用自动分级输出结构化中文日志。
func (r *MetricsRegistry) Observe(ctx context.Context, obs CallObservation) {
	ms := float64(obs.Duration.Microseconds()) / 1000.0
	if r != nil {
		key := obs.Provider + ":" + obs.Endpoint
		r.mu.Lock()
		b, ok := r.buckets[key]
		if !ok {
			b = &metricBucket{
				provider: obs.Provider,
				endpoint: obs.Endpoint,
				ring:     make([]float64, 0, metricsWindowSize),
			}
			r.buckets[key] = b
		}
		b.calls++
		if obs.Err != nil {
			b.failures++
			b.lastError = compactErrText(obs.Err)
		}
		if obs.Cached {
			b.cacheHits++
		}
		if obs.Fallback {
			b.fallbacks++
		}
		if obs.StatusCode > 0 {
			b.lastStatus = obs.StatusCode
		}
		b.lastAt = time.Now()
		b.totalMS += ms
		if ms > b.maxMS {
			b.maxMS = ms
		}
		if len(b.ring) < metricsWindowSize {
			b.ring = append(b.ring, ms)
		} else {
			b.ring[b.ringCursor] = ms
			b.ringCursor = (b.ringCursor + 1) % metricsWindowSize
		}
		r.mu.Unlock()
	}

	slowLimit := obs.SlowThreshold
	if slowLimit <= 0 {
		slowLimit = DefaultSlowCallThreshold
	}
	attrs := []any{
		"req_id", RequestID(ctx),
		"provider", obs.Provider,
		"endpoint", obs.Endpoint,
		"target", obs.Target,
		"duration_ms", obs.Duration.Milliseconds(),
		"cached", obs.Cached,
	}
	if obs.StatusCode > 0 {
		attrs = append(attrs, "status", obs.StatusCode)
	}
	if obs.Bytes > 0 {
		attrs = append(attrs, "bytes", obs.Bytes)
	}
	if obs.Fallback {
		attrs = append(attrs, "fallback", true)
	}
	if obs.Err != nil {
		attrs = append(attrs, "error", compactErrText(obs.Err))
		slog.Warn("第三方接口调用失败", attrs...)
		return
	}
	if !obs.Cached && obs.Duration >= slowLimit {
		slog.Warn("第三方接口慢响应", attrs...)
		return
	}
	if obs.Fallback {
		slog.Warn("第三方接口已切备源", attrs...)
		return
	}
	slog.Debug("第三方接口调用", attrs...)
}

// Snapshot 返回按 provider 与 endpoint 排序的指标快照列表。
func (r *MetricsRegistry) Snapshot() []EndpointMetric {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	out := make([]EndpointMetric, 0, len(r.buckets))
	for _, b := range r.buckets {
		avg := 0.0
		if b.calls > 0 {
			avg = roundMetric(b.totalMS / float64(b.calls))
		}
		out = append(out, EndpointMetric{
			Provider:   b.provider,
			Endpoint:   b.endpoint,
			Calls:      b.calls,
			Failures:   b.failures,
			CacheHits:  b.cacheHits,
			Fallbacks:  b.fallbacks,
			AvgMS:      avg,
			P95MS:      roundMetric(percentileFloat(b.ring, 95)),
			MaxMS:      roundMetric(b.maxMS),
			LastStatus: b.lastStatus,
			LastError:  b.lastError,
			LastAt:     b.lastAt.Format("15:04:05"),
		})
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b EndpointMetric) int {
		if c := strings.Compare(a.Provider, b.Provider); c != 0 {
			return c
		}
		return strings.Compare(a.Endpoint, b.Endpoint)
	})
	return out
}

func percentileFloat(samples []float64, pct int) float64 {
	n := len(samples)
	if n == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	idx := (n*pct + 99) / 100
	if idx < 1 {
		idx = 1
	}
	if idx > n {
		idx = n
	}
	return sorted[idx-1]
}

func roundMetric(v float64) float64 {
	return math.Round(v*10) / 10
}

// compactErrText 剥离 *url.Error 中冗长的完整查询 URL，仅保留简洁可读的底层错误原因。
func compactErrText(err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return strings.TrimSpace(ue.Err.Error())
	}
	return strings.TrimSpace(err.Error())
}
