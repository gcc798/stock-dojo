package radarjobs

import (
	"context"
	"log/slog"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
)

const (
	// startupCatchupDelay 服务启动后发起首次缺口检查的缓冲时长，避免与初始化并发争抢资源
	startupCatchupDelay = 3 * time.Second
	// wakeJumpThreshold 单拍墙钟跳变超过该阈值视为休眠唤醒并重新核对数据缺口
	wakeJumpThreshold = 2 * time.Minute
	// catchupIndexTimeout 补录前确认交易所最新交易日的超时上限
	catchupIndexTimeout = 8 * time.Second
	// catchupPoolTimeout 补录三日票池的最长等待时长
	catchupPoolTimeout = 100 * time.Second
)

// CatchupDeps 提供启动与休眠唤醒补录所需的本地最新日期查询、同步与通知回调。
type CatchupDeps struct {
	LatestRadarDate func(ctx context.Context, masterID string) string // 本地最新看板报告交易日（YYYY-MM-DD）
	LatestPoolDate  func(ctx context.Context) string                  // 本地三日票池最新交易日（YYYY-MM-DD）
	SyncPools       func(ctx context.Context) error                   // 幂等回溯补齐三日票池的回调
	Notifier        *FeishuNotifier                                   // 可选的主动信号与飞书推送器
}

type catchupMarket interface {
	FuyaoConfigured() bool
	HasFuyao() bool
	FetchIndicesWithDate(ctx context.Context) ([]market.IndexQuote, string, error)
}

// inIntradayPeak 判断当前上海时间是否处于工作日盘中采集高峰（09:25–15:05）。
func inIntradayPeak(now time.Time) bool {
	if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
		return false
	}
	clock := now.Format("15:04")
	return clock >= "09:25" && clock < "15:05"
}

// runCatchup 在非盘中高峰期执行一次有界缺口检查与补录，无论离线 2 天还是 30 天均只补最近有效窗口。
// 返回已确认或完成对齐的最新交易日；若因高峰避让、依赖不可用或查询失败跳过，则返回空字符串。
func (m *Manager) runCatchup(ctx context.Context, cfg Config, client catchupMarket, deps CatchupDeps, now time.Time) string {
	// 1：盘中高峰期交由当日正常采集覆盖，避免额外叠加请求。
	if inIntradayPeak(now) {
		return ""
	}
	if client == nil {
		return ""
	}
	// 2：已配置扶摇但处于熔断或当日额度用尽时直接止损，不重试且不回退东财。
	if client.FuyaoConfigured() && !client.HasFuyao() {
		slog.Info("跳过开机/唤醒数据补录：扶摇暂不可用")
		return ""
	}

	// 3：用 1 次指数快照锚定交易所权威最新交易日，避免周末/节假日误判。
	idxCtx, idxCancel := context.WithTimeout(ctx, catchupIndexTimeout)
	_, latestDate, err := client.FetchIndicesWithDate(idxCtx)
	idxCancel()
	if err != nil || latestDate == "" {
		if ctx.Err() == nil && err != nil {
			slog.Warn("开机/唤醒缺口检查失败，跳过本轮补录", "error", err)
		}
		return ""
	}

	// 4：对比本地三日票池与客观看板日期，仅对落后项执行有界补录。
	var poolDate, radarDate string
	if deps.LatestPoolDate != nil {
		poolDate = deps.LatestPoolDate(ctx)
	}
	if deps.LatestRadarDate != nil {
		radarDate = deps.LatestRadarDate(ctx, cfg.MasterID)
	}
	needPool := deps.SyncPools != nil && poolDate < latestDate
	needRadar := deps.LatestRadarDate != nil && radarDate < latestDate
	if !needPool && !needRadar {
		m.mu.Lock()
		m.lastCatchupDate = latestDate
		m.mu.Unlock()
		return latestDate
	}

	m.mu.Lock()
	m.catchupRunning = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.catchupRunning = false
		m.mu.Unlock()
	}()

	var poolSynced, radarSubmitted bool
	if needPool {
		poolCtx, poolCancel := context.WithTimeout(ctx, catchupPoolTimeout)
		poolErr := deps.SyncPools(poolCtx)
		poolCancel()
		if poolErr != nil {
			if ctx.Err() == nil {
				slog.Warn("开机/唤醒三日票池补录失败，保留已有数据", "target_date", latestDate, "error", poolErr)
			}
		} else {
			poolSynced = true
		}
	}
	if needRadar && ctx.Err() == nil {
		admission := m.submitScheduled(radar.RefreshRequest{MasterID: cfg.MasterID, Mode: "fast"}, true)
		radarSubmitted = admission == scheduledStarted || admission == scheduledMerged
	}

	if poolSynced || radarSubmitted {
		m.mu.Lock()
		m.lastCatchupDate = latestDate
		m.mu.Unlock()
	}
	slog.Info("开机/唤醒有界数据补录完成",
		"target_date", latestDate,
		"local_pool_date", poolDate,
		"local_radar_date", radarDate,
		"pool_synced", poolSynced,
		"radar_submitted", radarSubmitted,
	)
	return latestDate
}
