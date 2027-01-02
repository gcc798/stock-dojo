package market

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"

	"golang.org/x/sync/singleflight"
	"stock-dojo/internal/infra"
)

// Client 管理 A 股供应商传输、请求合并及各类行情缓存，选源按数据项定义。
type Client struct {
	quoteTasks            infra.TaskDrain                                                      // 关停时等待在途报价采集完成
	intradayRecorder      func(context.Context, string, string, string, []IntradayPoint) error // 写入已确认交易日的按需分时回调
	publicSourcePools     map[string]*infra.Pool                                               // 为每个公开备源单独限速的请求池
	quotes                QuoteStore                                                           // 持久化共享最新报价的可选仓库
	quoteFlights          singleflight.Group                                                   // 合并相同标的集合与字段要求的在途请求
	breakers              map[string]*infra.Breaker                                            // 初始化后只读，按行情源隔离故障
	httpClient            *http.Client                                                         // 带超时控制的行情 HTTP 客户端
	httpPool              *infra.Pool                                                          // 跨请求共享的第三方 HTTP 有界并发与平滑限速池
	fuyaoPool             *infra.Pool                                                          // 同花顺扶摇专属平滑并发池（遵循官方 QPS 限流约束）
	metrics               *infra.MetricsRegistry                                               // 第三方行情接口耗时、缓存命中与失败率指标注册表
	mu                    sync.Mutex                                                           // 保护内存缓存与扶摇密钥/熔断状态读写的互斥锁
	fuyaoAPIKey           string                                                               // 同花顺扶摇官方 API Key（仅内存持有，严禁写日志）
	fuyaoDailyLimitedDate string                                                               // 触发扶摇日限额时的上海日期（YYYY-MM-DD），当日自动熔断降级
	snapCache             map[string]cachedSnapshot                                            // 个股多维快照短周期缓存（键为 代码:时段）
	breadCache            map[string]cachedBreadth                                             // 全市场涨停情绪池短周期缓存（键为 YYYYMMDD）
	lhbBoardCache         *cachedLHBBoard                                                      // 扶摇全市场龙虎榜短周期缓存（1 次拉全市场，多股共享 0ms 命中）
	thsIndustryCache      *cachedTHSIndustries                                                 // 扶摇同花顺行业指数目录长周期缓存（12 小时）
	monitorCache          *cachedAbnormalMonitors                                              // 扶摇交易所严重异动与重点监控长周期缓存（6 小时）
	ladderCache           *cachedLimitUpLadder                                                 // 扶摇连板天梯短周期缓存
	topicPoolCache        *cachedTopicPools                                                    // 涨跌停情绪池短周期缓存（25 秒，保护高频自刷配额）
	datedTopicCache       map[string]cachedPoolStocks                                          // 短期缓存完整单日涨停与炸板名单
	hotStockCache         *cachedPoolStocks                                                    // 扶摇热股与飙升榜短周期缓存（30 秒）
	hotIndCache           *cachedHotSectors                                                    // 扶摇领涨行业快照短周期缓存（30 秒）
	stockIndMap           map[string]string                                                    // 股票代码 -> 同花顺行业名静态映射缓存
	anomalyCache          map[string]cachedAnomaly                                             // 股票代码 -> 当日异动解读短周期缓存（45 秒）
	intradayCache         map[string]cachedIntraday                                            // 股票代码 -> 当日分时短周期缓存（55 秒，防止高频自刷触发反爬）
	tradingDates          *cachedTradingDates                                                  // 交易所交易日历内存缓存（6 小时）
	tdx                   *tdxClient                                                           // 通达信 TCP 免费行情客户端（按需初始化）
}

// NewClient 创建带超时控制、内存缓存、并发池与耗时可观测能力的行情客户端。
func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{Timeout: marketHTTPTimeout},
		httpPool:   infra.NewRateLimitedPool(defaultMarketHTTPWorkers, defaultMarketHTTPGap),
		fuyaoPool:  infra.NewRateLimitedPool(fuyaoDefaultWorkers, fuyaoMinRequestGap),
		metrics:    infra.NewMetricsRegistry(),
		snapCache:  map[string]cachedSnapshot{},
		breadCache: map[string]cachedBreadth{},
	}
}

// Metrics 返回行情客户端内置的第三方接口耗时指标注册表，供看板监控与 DuckDB 落盘复用。
func (c *Client) Metrics() *infra.MetricsRegistry {
	if c == nil {
		return nil
	}
	return c.metrics
}

// HTTPPool 返回共享的第三方 HTTP 并发控制器，便于上层批处理复用同一限流边界。
func (c *Client) HTTPPool() *infra.Pool {
	if c == nil {
		return nil
	}
	return c.httpPool
}

// SetHTTPClientForTest 允许跨包单元测试注入自定义 HTTP 客户端，同时隔离通达信真实 TCP 外呼，并返回恢复函数。
func (c *Client) SetHTTPClientForTest(client *http.Client) func() {
	prev := c.httpClient
	c.httpClient = client
	c.mu.Lock()
	prevTDX := c.tdx
	c.tdx = &tdxClient{
		hosts: []string{"test-offline"},
		dial: func(context.Context, string) (net.Conn, error) {
			return nil, errors.New("测试模式已隔离通达信外网 TCP")
		},
	}
	c.mu.Unlock()
	return func() {
		c.httpClient = prev
		c.mu.Lock()
		c.tdx = prevTDX
		c.mu.Unlock()
	}
}
