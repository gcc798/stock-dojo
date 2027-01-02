package infra

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"time"
)

// 默认协程池并发上限与单任务慢执行告警阈值。
const (
	defaultPoolSlowThreshold = 1500 * time.Millisecond
)

// Pool 提供可复用的有界并发信号量与可选的最小启动间隔限流，适用于控制对同一第三方接口的并发压力。
type Pool struct {
	sem      chan struct{} // 并发槽位信号量
	minGap   time.Duration // 相邻两次启动的最小时间间隔（0 表示不限速）
	rateMu   sync.Mutex    // 保护最近一次启动时间
	lastTick time.Time     // 上一次获取执行权的时间戳
}

// NewPool 创建一个最大并发度为 maxWorkers 的可复用协程并发控制器；maxWorkers <= 0 时默认取 CPU 核数。
func NewPool(maxWorkers int) *Pool {
	return NewRateLimitedPool(maxWorkers, 0)
}

// NewRateLimitedPool 创建同时约束最大并发度与相邻任务最小启动间隔的并发控制器。
func NewRateLimitedPool(maxWorkers int, minGap time.Duration) *Pool {
	if maxWorkers <= 0 {
		maxWorkers = max(runtime.NumCPU(), 2)
	}
	if minGap < 0 {
		minGap = 0
	}
	return &Pool{
		sem:    make(chan struct{}, maxWorkers),
		minGap: minGap,
	}
}

// Acquire 获取一个并发执行槽位并遵守最小启动间隔；当 ctx 被取消或超时时立即返回错误。
func (p *Pool) Acquire(ctx context.Context) error {
	if p == nil {
		return nil
	}
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if p.minGap <= 0 {
		return nil
	}
	p.rateMu.Lock()
	wait := time.Until(p.lastTick.Add(p.minGap))
	if wait > 0 {
		p.lastTick = p.lastTick.Add(p.minGap)
	} else {
		p.lastTick = time.Now()
	}
	p.rateMu.Unlock()
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		p.Release()
		return ctx.Err()
	}
}

// Release 归还一个并发执行槽位。
func (p *Pool) Release() {
	if p == nil {
		return
	}
	<-p.sem
}

// BatchOptions 定义单次协程池批处理的并发度、失败策略与可观测日志配置。
type BatchOptions struct {
	Name          string        // 批次标识名（如 radar_wave1 / radar_enrich），用于结构化日志定位
	Workers       int           // 最大并发 worker 数；<=0 时默认为 CPU 核数
	FailFast      bool          // 为 true 时任一任务失败即取消其余未完成任务；默认 false（部分失败容忍）
	Limiter       *Pool         // 可选：跨批次共享的底层并发/限速控制器（如东财全局 HTTP 并发上限）
	SlowThreshold time.Duration // 批次耗时超过该阈值时输出 warn 级日志；<=0 时使用默认值
	Quiet         bool          // 为 true 时不输出汇总日志（适用于高频极短纯计算）
}

// TaskResult 封装单个并发任务的执行结果、错误与耗时。
type TaskResult[R any] struct {
	Label    string        // 任务标签（便于定位最慢或失败的具体标的/接口）
	Value    R             // 成功时返回的结果值
	Err      error         // 失败、超时、取消或 panic 转换后的错误
	Duration time.Duration // 单任务执行耗时
}

// BatchStats 汇总整批协程池执行的吞吐、成功率与长尾耗时指标。
type BatchStats struct {
	Name            string        // 批次名称
	Total           int           // 总任务数
	Succeeded       int           // 成功任务数
	Failed          int           // 失败或取消任务数
	TotalDuration   time.Duration // 整批端到端墙钟耗时
	SlowestLabel    string        // 耗时最长的单个任务标签
	SlowestDuration time.Duration // 耗时最长的单个任务耗时
	P95Duration     time.Duration // 单任务耗时的 P95 分位值
}

// RunBatch 使用有界协程池并发处理 items，并按原切片顺序返回每个任务的结果与整批统计指标。
// 函数保证：支持 Context 取消传播、单任务 panic 恢复不崩进程、以及按 FailFast 或 BestEffort 策略收尾。
func RunBatch[T any, R any](
	ctx context.Context,
	opts BatchOptions,
	items []T,
	labelFn func(item T, idx int) string,
	fn func(ctx context.Context, item T) (R, error),
) ([]TaskResult[R], BatchStats) {
	started := time.Now()
	total := len(items)
	stats := BatchStats{Name: opts.Name, Total: total}
	if total == 0 {
		return nil, stats
	}

	// 1：确定并发度并派生可取消子 Context（FailFast 模式下遇错立刻中断其余任务）。
	workers := opts.Workers
	if workers <= 0 {
		workers = max(runtime.NumCPU(), 2)
	}
	if workers > total {
		workers = total
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if opts.FailFast {
		runCtx, cancel = context.WithCancel(ctx)
		defer cancel()
	}

	results := make([]TaskResult[R], total)
	jobs := make(chan int, total)
	for i := range total {
		jobs <- i
	}
	close(jobs)

	// 2：启动固定数量 worker 消费任务队列，隔离每个任务的 panic 并记录单任务耗时。
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for idx := range jobs {
				item := items[idx]
				label := fmt.Sprintf("#%d", idx)
				if labelFn != nil {
					if custom := labelFn(item, idx); custom != "" {
						label = custom
					}
				}
				if err := runCtx.Err(); err != nil {
					results[idx] = TaskResult[R]{Label: label, Err: err}
					continue
				}
				if opts.Limiter != nil {
					if err := opts.Limiter.Acquire(runCtx); err != nil {
						results[idx] = TaskResult[R]{Label: label, Err: err}
						continue
					}
				}

				taskStart := time.Now()
				val, err := runTaskSafely(runCtx, item, fn)
				elapsed := time.Since(taskStart)

				if opts.Limiter != nil {
					opts.Limiter.Release()
				}
				results[idx] = TaskResult[R]{
					Label:    label,
					Value:    val,
					Err:      err,
					Duration: elapsed,
				}
				if err != nil && opts.FailFast && cancel != nil {
					cancel()
				}
			}
		})
	}
	wg.Wait()

	// 3：汇总成功率、最慢任务与 P95 耗时，按统一中文结构化格式记录可观测日志。
	stats.TotalDuration = time.Since(started)
	durations := make([]time.Duration, 0, total)
	for _, res := range results {
		if res.Err != nil {
			stats.Failed++
		} else {
			stats.Succeeded++
		}
		if res.Duration > 0 {
			durations = append(durations, res.Duration)
			if res.Duration > stats.SlowestDuration {
				stats.SlowestDuration = res.Duration
				stats.SlowestLabel = res.Label
			}
		}
	}
	stats.P95Duration = percentileDuration(durations, 95)

	if !opts.Quiet && opts.Name != "" {
		slowLimit := opts.SlowThreshold
		if slowLimit <= 0 {
			slowLimit = defaultPoolSlowThreshold
		}
		slowestText := "-"
		if stats.SlowestLabel != "" {
			slowestText = fmt.Sprintf("%s(%dms)", stats.SlowestLabel, stats.SlowestDuration.Milliseconds())
		}
		attrs := []any{
			"req_id", RequestID(ctx),
			"pool", opts.Name,
			"workers", workers,
			"tasks", stats.Total,
			"ok", stats.Succeeded,
			"fail", stats.Failed,
			"total_ms", stats.TotalDuration.Milliseconds(),
			"p95_ms", stats.P95Duration.Milliseconds(),
			"slowest", slowestText,
		}
		if stats.Failed > 0 || stats.TotalDuration >= slowLimit {
			slog.Warn("协程池批次完成", attrs...)
		} else {
			slog.Info("协程池批次完成", attrs...)
		}
	}
	return results, stats
}

func runTaskSafely[T any, R any](ctx context.Context, item T, fn func(context.Context, T) (R, error)) (val R, err error) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("协程池任务发生 panic 已隔离", "req_id", RequestID(ctx), "panic", fmt.Sprint(r), "stack", firstStackLine(debug.Stack()))
			err = fmt.Errorf("任务执行异常 panic: %v", r)
		}
	}()
	return fn(ctx, item)
}

func firstStackLine(stack []byte) string {
	for _, line := range slices.DeleteFunc(splitLines(string(stack)), func(s string) bool { return s == "" }) {
		if len(line) > 0 && line[0] != '\t' {
			continue
		}
		return line
	}
	return ""
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := range len(s) {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func percentileDuration(samples []time.Duration, pct int) time.Duration {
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
