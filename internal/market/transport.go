package market

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

const (
	marketHTTPTimeout        = 6 * time.Second // 单次外部行情 HTTP 请求超时上限
	maxMarketResponseBytes   = 2 << 20         // 单次行情响应体最大读取字节数（2 MiB）
	defaultMarketHTTPWorkers = 8               // 面向第三方公开行情源的全局最大并发度
	// defaultMarketHTTPGap 公开行情公共并发池的默认发起间隔
	defaultMarketHTTPGap = 15 * time.Millisecond
)

func (c *Client) getBytes(ctx context.Context, rawURL string) ([]byte, error) {
	return c.observedGet(ctx, inferProvider(rawURL), "raw", "", rawURL)
}

func inferProvider(rawURL string) string {
	switch {
	case strings.Contains(rawURL, "gtimg.cn"):
		return "tencent"
	case strings.Contains(rawURL, "sina.cn") || strings.Contains(rawURL, "sinajs.cn"):
		return "sina"
	case strings.Contains(rawURL, "cninfo.com.cn"):
		return "cninfo"
	case strings.Contains(rawURL, "cls.cn"):
		return "cls"
	case strings.Contains(rawURL, "yahoo.com"):
		return "yahoo"
	default:
		return "external"
	}
}

// SetPublicSourceLimits 在服务启动时为公开备源设置独立的请求节奏。
func (c *Client) SetPublicSourceLimits(workers int, gap time.Duration) {
	c.publicSourcePools = make(map[string]*utils.Pool)
	for _, source := range []string{"tencent", "sina", "cninfo", "cls", "yahoo"} {
		c.publicSourcePools[source] = utils.NewRateLimitedPool(workers, gap)
	}
}

// observedGet 通过共享有界并发池执行第三方 HTTP GET，统一采集耗时、状态码、字节数与慢响应/失败日志。
func (c *Client) observedGet(ctx context.Context, provider, endpoint, target, rawURL string) (_ []byte, resultErr error) {
	if sourcePool := c.publicSourcePools[provider]; sourcePool != nil {
		if err := sourcePool.Acquire(ctx); err != nil {
			return nil, err
		}
		defer sourcePool.Release()
	}
	if c.httpPool != nil {
		if err := c.httpPool.Acquire(ctx); err != nil {
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: provider,
				Endpoint: endpoint,
				Target:   target,
				Err:      err,
			})
			return nil, err
		}
		defer c.httpPool.Release()
	}

	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: provider,
			Endpoint: endpoint,
			Target:   target,
			Duration: time.Since(started),
			Err:      err,
		})
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")
	if strings.Contains(rawURL, "sinajs.cn") || strings.Contains(rawURL, "sina.cn") {
		req.Header.Set("Referer", "https://finance.sina.com.cn/")
	}
	if strings.Contains(rawURL, "cninfo.com.cn") {
		req.Header.Set("Referer", "https://www.cninfo.com.cn/")
	}

	finish, err := c.breakers[provider].Begin(time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { finish(utils.ClassifyDependencyFailure(resultErr)) }()

	res, err := c.httpClient.Do(req)
	if err != nil {
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: provider,
			Endpoint: endpoint,
			Target:   target,
			Duration: time.Since(started),
			Err:      err,
		})
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		statusErr := utils.StatusError(res)
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   provider,
			Endpoint:   endpoint,
			Target:     target,
			StatusCode: res.StatusCode,
			Duration:   time.Since(started),
			Err:        statusErr,
		})
		return nil, statusErr
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, maxMarketResponseBytes))
	c.metrics.Observe(ctx, utils.CallObservation{
		Provider:   provider,
		Endpoint:   endpoint,
		Target:     target,
		StatusCode: res.StatusCode,
		Bytes:      len(body),
		Duration:   time.Since(started),
		Err:        err,
	})
	return body, err
}

// SetBreakerConfig 在服务启动阶段按行情源配置独立熔断器。
func (c *Client) SetBreakerConfig(config utils.BreakerConfig) {
	c.breakers = make(map[string]*utils.Breaker)
	for _, provider := range []string{"fuyao", "tdx", "tencent", "sina", "cninfo", "cls", "yahoo"} {
		c.breakers[provider] = &utils.Breaker{Config: config}
	}
}

// BreakerStatus 返回各行情源的冷却截止时刻。
func (c *Client) BreakerStatus() map[string]time.Time {
	status := map[string]time.Time{}
	for provider, breaker := range c.breakers {
		if until := breaker.OpenUntil(); !until.IsZero() {
			status[provider] = until
		}
	}
	return status
}
