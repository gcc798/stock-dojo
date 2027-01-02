package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

// 同花顺扶摇（HiThink Finance）官方 API 基础配置常量。
const (
	// fuyaoBaseURL 同花顺扶摇数据接口根地址
	fuyaoBaseURL = "https://fuyao.aicubes.cn"
	// fuyaoDefaultWorkers 扶摇请求默认最大并发数
	fuyaoDefaultWorkers = 4
	// fuyaoMinRequestGap 扶摇相邻请求的默认最小发起间隔
	fuyaoMinRequestGap       = 60 * time.Millisecond
	fuyaoHistoricalBatchSize = 10 // 官方 historical-batch 单次上限 10 只标的
	fuyaoRecentCalendarDays  = 45 // 拉取近 20 个交易日所需的自然日回溯窗口
)

// SetFuyaoAPIKey 配置同花顺扶摇官方 API Key（仅存于内存，严禁写入日志）；传入空字符串表示仅用免费源。
func (c *Client) SetFuyaoAPIKey(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.fuyaoAPIKey = strings.TrimSpace(key)
	c.fuyaoDailyLimitedDate = ""
	c.mu.Unlock()
}

// FuyaoConfigured 用于在扶摇冷却期间保持原有备用报价优先级。
func (c *Client) FuyaoConfigured() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fuyaoAPIKey != ""
}

// HasFuyao 判断扶摇是否可用，冷却或日额度用尽时直接选择备源。
func (c *Client) HasFuyao() bool {
	if c == nil {
		return false
	}
	now := ShanghaiNow()
	if breaker := c.breakers["fuyao"]; breaker != nil && now.Before(breaker.OpenUntil()) {
		return false
	}
	today := now.Format(time.DateOnly)
	c.mu.Lock()
	active := c.fuyaoAPIKey != "" && c.fuyaoDailyLimitedDate != today
	c.mu.Unlock()
	return active
}

// FuyaoTHSCode 将 6 位 A 股代码转换为同花顺标准 thscode（如 600519.SH / 300059.SZ / 920001.BJ）。
func FuyaoTHSCode(code, market string) string {
	code = ExtractCode(code)
	if code == "" {
		return ""
	}
	if market == "" {
		market = MarketPrefix(code)
	}
	return code + "." + strings.ToUpper(market)
}

type fuyaoEnvelope struct {
	Code      int             `json:"code"`       // 扶摇业务状态码
	Message   string          `json:"message"`    // 扶摇返回的业务提示
	RequestID string          `json:"request_id"` // 供供应商排查的请求标识
	Data      json.RawMessage `json:"data"`       // 尚未按端点解码的业务数据
}

// fuyaoGet 通过扶摇专属平滑并发池发起 GET 请求，校验响应信封与限流状态，并记录耗时指标。
func (c *Client) fuyaoGet(ctx context.Context, endpointTag, target, pathWithQuery string) (json.RawMessage, error) {
	if !c.HasFuyao() {
		return nil, errors.New("未启用扶摇数据源或今日额度已熔断")
	}
	if c.fuyaoPool != nil {
		if err := c.fuyaoPool.Acquire(ctx); err != nil {
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: "fuyao",
				Endpoint: endpointTag,
				Target:   target,
				Err:      err,
			})
			return nil, err
		}
		defer c.fuyaoPool.Release()
	}

	c.mu.Lock()
	apiKey := c.fuyaoAPIKey
	c.mu.Unlock()

	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fuyaoBaseURL+pathWithQuery, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-api-key", apiKey)
	req.Header.Set("Accept", "application/json")

	finish, err := c.breakers["fuyao"].Begin(time.Now())
	if err != nil {
		return nil, err
	}
	var breakerErr error
	defer func() { finish(utils.ClassifyDependencyFailure(breakerErr)) }()

	res, err := c.httpClient.Do(req)
	if err != nil {
		breakerErr = err
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: endpointTag,
			Target:   target,
			Duration: time.Since(started),
			Err:      err,
		})
		return nil, err
	}
	defer res.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(res.Body, maxMarketResponseBytes))
	if readErr != nil {
		breakerErr = readErr
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Duration:   time.Since(started),
			Err:        readErr,
		})
		return nil, readErr
	}

	var env fuyaoEnvelope
	unmarshalErr := json.Unmarshal(body, &env)
	if res.StatusCode == http.StatusTooManyRequests || env.Code == 4001 {
		status := utils.StatusError(res)
		status.Status = http.StatusTooManyRequests
		breakerErr = status
		msg := strings.TrimSpace(env.Message)
		if strings.Contains(strings.ToLower(msg), "daily_limited") {
			today := ShanghaiNow().Format("2006-01-02")
			c.mu.Lock()
			c.fuyaoDailyLimitedDate = today
			c.mu.Unlock()
			slog.Warn("同花顺扶摇触发今日额度上限，今日剩余扶摇请求已暂停（不回退东财）", "req_id", utils.RequestID(ctx))
		}
		limitErr := fmt.Errorf("扶摇限流(HTTP %d code=%d msg=%s)", res.StatusCode, env.Code, msg)
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        limitErr,
		})
		return nil, limitErr
	}

	if res.StatusCode != http.StatusOK {
		statusErr := utils.StatusError(res)
		breakerErr = statusErr
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        statusErr,
		})
		return nil, statusErr
	}
	if unmarshalErr != nil {
		breakerErr = unmarshalErr
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        unmarshalErr,
		})
		return nil, unmarshalErr
	}
	if env.Code != 0 {
		bizErr := fmt.Errorf("扶摇业务错误(code=%d msg=%s)", env.Code, env.Message)
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        bizErr,
		})
		return nil, bizErr
	}

	c.metrics.Observe(ctx, utils.CallObservation{
		Provider:   "fuyao",
		Endpoint:   endpointTag,
		Target:     target,
		StatusCode: res.StatusCode,
		Bytes:      len(body),
		Duration:   time.Since(started),
	})
	return env.Data, nil
}
