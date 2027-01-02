package market

import (
	"slices"
	"time"
)

// DataQuality 表示数据块经统一数据与时间质量层校验后的可信度状态。
type DataQuality string

const (
	QualityOK          DataQuality = "ok"           // 来源明确、时间有效且核心字段完整
	QualityPartial     DataQuality = "partial"      // 主体可用但存在部分缺项字段（缺失字段不可用 0 冒充）
	QualityStale       DataQuality = "stale"        // 命中本地缓存但已超出当前时段新鲜度要求
	QualityMissing     DataQuality = "missing"      // 业务无数据（如盘前无分时、无龙虎榜上榜）
	QualityFetchFailed DataQuality = "fetch_failed" // 上游请求失败或处于熔断冷却期
)

// KlinePeriod 定义系统支持的多周期前复权 K 线粒度。
type KlinePeriod string

const (
	PeriodDay   KlinePeriod = "day"   // 前复权日 K 线
	PeriodWeek  KlinePeriod = "week"  // 前复权周 K 线
	PeriodMonth KlinePeriod = "month" // 前复权月 K 线
)

// DataProvenance 描述单个数据块的来源、时间与质量溯源元数据（数据与时间一等公民契约）。
type DataProvenance struct {
	Source       string      `json:"source"`                  // 实际命中的供应商标识（如 fuyao / tdx / tencent / sina / cninfo / jin10 / cls / yahoo）
	Quality      DataQuality `json:"quality"`                 // 数据质量状态：ok / partial / stale / missing / fetch_failed
	AsOf         time.Time   `json:"as_of,omitzero"`          // 上游源时间（Asia/Shanghai），严禁用本地抓取时间冒充
	ReceivedAt   time.Time   `json:"received_at,omitzero"`    // 本系统成功接收该数据块的本地时间
	TradeDate    string      `json:"trade_date,omitempty"`    // 权威归属交易日（YYYY-MM-DD）
	SessionPhase string      `json:"session_phase,omitempty"` // 交易时段标签
	Granularity  string      `json:"granularity,omitempty"`   // 粒度标记（如 1m / 5m / 1d / 1w / 1M）
	Note         string      `json:"note,omitempty"`          // 降级或缺失原因说明
}

// ProviderHealth 描述单个行情数据源的实时运行健康度、熔断状态与性能指标。
type ProviderHealth struct {
	Provider      string  `json:"provider"`                 // 供应商标识
	Status        string  `json:"status"`                   // ok / degraded / circuit_open / unconfigured
	CooldownUntil string  `json:"cooldown_until,omitempty"` // 熔断冷却截止时间（Asia/Shanghai）
	Calls         int64   `json:"calls"`                    // 累计调用次数
	Failures      int64   `json:"failures"`                 // 累计失败次数
	CacheHits     int64   `json:"cache_hits"`               // 缓存命中次数
	SuccessRate   float64 `json:"success_rate_pct"`         // 成功率（%），无调用时为 0
	AvgMS         float64 `json:"avg_ms"`                   // 平均耗时（毫秒）
	P95MS         float64 `json:"p95_ms"`                   // P95 耗时（毫秒）
}

// HealthSummary 汇总所有已注册行情数据源的实时健康状态、熔断倒计时与指标，供 /api/market/health 观测。
func (c *Client) HealthSummary() []ProviderHealth {
	if c == nil {
		return nil
	}
	now := ShanghaiNow()
	openUntil := c.BreakerStatus()

	type agg struct {
		calls     int64
		failures  int64
		cacheHits int64
		weighted  float64
		maxP95    float64
	}
	byProvider := map[string]*agg{}
	if c.metrics != nil {
		for _, ep := range c.metrics.Snapshot() {
			a := byProvider[ep.Provider]
			if a == nil {
				a = &agg{}
				byProvider[ep.Provider] = a
			}
			a.calls += ep.Calls
			a.failures += ep.Failures
			a.cacheHits += ep.CacheHits
			a.weighted += ep.AvgMS * float64(ep.Calls)
			if ep.P95MS > a.maxP95 {
				a.maxP95 = ep.P95MS
			}
		}
	}

	providers := []string{"fuyao", "tdx", "tencent", "sina", "cninfo", "cls", "yahoo"}
	for p := range byProvider {
		if !slices.Contains(providers, p) {
			providers = append(providers, p)
		}
	}

	out := make([]ProviderHealth, 0, len(providers))
	for _, p := range providers {
		item := ProviderHealth{Provider: p, Status: "ok"}
		if p == "fuyao" && !c.FuyaoConfigured() {
			item.Status = "unconfigured"
		}
		if until, ok := openUntil[p]; ok && until.After(now) {
			item.Status = "circuit_open"
			item.CooldownUntil = until.In(now.Location()).Format("2006-01-02 15:04:05")
		}
		if a := byProvider[p]; a != nil {
			item.Calls = a.calls
			item.Failures = a.failures
			item.CacheHits = a.cacheHits
			if a.calls > 0 {
				item.SuccessRate = round2(float64(a.calls-a.failures) / float64(a.calls) * 100)
				item.AvgMS = round2(a.weighted / float64(a.calls))
				if item.Status == "ok" && item.SuccessRate < 80 {
					item.Status = "degraded"
				}
			}
			item.P95MS = round2(a.maxP95)
		}
		out = append(out, item)
	}
	return out
}
