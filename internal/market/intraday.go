package market

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

type cachedIntraday struct {
	summary   *IntradaySummary // 当前缓存的分时节奏与来源
	points    []IntradayPoint  // 与摘要同批的分时采样点
	expiresAt time.Time        // 按股分时缓存的截止时间
}

// SetIntradayRecorder 将通过日期校验的按需分时接到时序仓库。
func (c *Client) SetIntradayRecorder(save func(context.Context, string, string, string, []IntradayPoint) error) {
	c.intradayRecorder = save
}

// FetchIntradaySeries 复用按股缓存，回源时依次尝试新浪 5 分钟、腾讯与东财分时。
func (c *Client) FetchIntradaySeries(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, []IntradayPoint, error) {
	return c.fetchIntradaySeries(ctx, stock, prevClose, openPct, "")
}

// FetchIntradaySeriesForDate 仅返回与指定交易日相符的分钟走势；错日或无日期时继续尝试备源。
func (c *Client) FetchIntradaySeriesForDate(ctx context.Context, stock StockInfo, prevClose, openPct float64, tradeDate string) (*IntradaySummary, []IntradayPoint, error) {
	if _, err := time.Parse(time.DateOnly, tradeDate); err != nil {
		return nil, nil, fmt.Errorf("分时查询交易日无效: %w", err)
	}
	return c.fetchIntradaySeries(ctx, stock, prevClose, openPct, tradeDate)
}

// fetchIntradaySeries 按源顺序取首个匹配交易日的分时数据，兼容未指定日期的调用方。
func (c *Client) fetchIntradaySeries(ctx context.Context, stock StockInfo, prevClose, openPct float64, expectedDate string) (*IntradaySummary, []IntradayPoint, error) {
	now := ShanghaiNow()
	code := ExtractCode(stock.Code)
	c.mu.Lock()
	if c.intradayCache != nil {
		if cached, ok := c.intradayCache[code]; ok && now.Before(cached.expiresAt) &&
			(expectedDate == "" || cached.summary.TradeDate == expectedDate) {
			sumCopy := *cached.summary
			ptsCopy := append([]IntradayPoint(nil), cached.points...)
			c.mu.Unlock()
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: "memory",
				Endpoint: "intraday",
				Target:   code,
				Cached:   true,
			})
			return &sumCopy, ptsCopy, nil
		}
	}
	c.mu.Unlock()

	saveCache := func(sum *IntradaySummary, pts []IntradayPoint) {
		if sum == nil || len(pts) == 0 || code == "" {
			return
		}
		ttl := 55 * time.Second
		if SessionState(now) == "盘后收盘" {
			ttl = 10 * time.Minute
		}
		sumCopy := *sum
		ptsCopy := append([]IntradayPoint(nil), pts...)
		c.mu.Lock()
		if c.intradayCache == nil {
			c.intradayCache = map[string]cachedIntraday{}
		}
		c.intradayCache[code] = cachedIntraday{
			summary:   &sumCopy,
			points:    ptsCopy,
			expiresAt: now.Add(ttl),
		}
		c.mu.Unlock()
	}

	type source func(context.Context, StockInfo, float64, float64) (*IntradaySummary, []IntradayPoint, error)
	var lastErr error
	for _, provider := range []struct {
		name  string // 供应商或任务的内部来源标识
		fetch source // 从一个行情源拉取分时的函数
	}{
		{"sina", c.fetchSinaIntraday}, {"tencent", c.fetchTencentIntraday}, {"eastmoney", c.fetchEMIntraday},
	} {
		summary, points, err := provider.fetch(ctx, stock, prevClose, openPct)
		if err != nil {
			lastErr = err
			continue
		}
		if summary == nil || len(points) == 0 || (expectedDate != "" && summary.TradeDate != expectedDate) {
			lastErr = errors.New("没有指定交易日的分时数据")
			continue
		}
		summary.Source = provider.name
		summary.IntervalMinutes = IntradayIntervalMinutes(provider.name)
		saveCache(summary, points)
		return summary, points, nil
	}
	return nil, nil, lastErr
}

// IntradayIntervalMinutes 返回已知供应商接口的分时粒度，未知来源返回零。
func IntradayIntervalMinutes(source string) int {
	switch source {
	case "sina":
		return 5
	case "tencent", "eastmoney":
		return 1
	default:
		return 0
	}
}

// SummarizeIntradayPoints 根据标准分钟分时序列计算涨停触及、炸板回撤、VWAP 偏离与早午盘强弱摘要（同时供 DuckDB 缓存复用）。
func SummarizeIntradayPoints(stock StockInfo, points []IntradayPoint, prevClose, openPct float64) *IntradaySummary {
	if len(points) == 0 {
		return nil
	}
	if prevClose <= 0 && points[0].Price > 0 {
		prevClose = points[0].Price / (1 + points[0].PctChg/100)
	}
	limitPct := 10.0
	if strings.Contains(strings.ToUpper(stock.Name), "ST") {
		limitPct = 5.0
	} else if strings.HasPrefix(stock.Code, "30") || strings.HasPrefix(stock.Code, "68") {
		limitPct = 20.0
	} else if stock.Market == "bj" {
		limitPct = 30.0
	}

	var highPrice, lowPrice, lastPrice, lastAvgPrice, morningClose float64
	var highTime, lowTime string
	lowPrice = math.MaxFloat64
	for _, pt := range points {
		if pt.Price <= 0 {
			continue
		}
		if pt.Price > highPrice {
			highPrice = pt.Price
			highTime = pt.Minute
		}
		if pt.Price < lowPrice {
			lowPrice = pt.Price
			lowTime = pt.Minute
		}
		if pt.Minute == "11:30" {
			morningClose = pt.Price
		}
		lastPrice = pt.Price
		if pt.AvgPrice > 0 {
			lastAvgPrice = pt.AvgPrice
		} else {
			lastAvgPrice = pt.Price
		}
	}
	if lastPrice <= 0 || prevClose <= 0 {
		return nil
	}
	if openPct == 0 && points[0].Price > 0 {
		openPct = round2((points[0].Price - prevClose) / prevClose * 100)
	}
	highPct := round2((highPrice - prevClose) / prevClose * 100)
	lowPct := round2((lowPrice - prevClose) / prevClose * 100)
	lastPct := round2((lastPrice - prevClose) / prevClose * 100)
	hitLimit := highPct >= limitPct-0.25
	brokenLimit := hitLimit && lastPct < limitPct-0.35
	pullback := round2(highPct - lastPct)
	rebound := round2(lastPct - lowPct)
	aboveVWAP := 0.0
	if lastAvgPrice > 0 {
		aboveVWAP = round2((lastPrice - lastAvgPrice) / lastAvgPrice * 100)
	}

	var desc []string
	desc = append(desc, fmt.Sprintf("开盘 %+.2f%%", openPct))
	desc = append(desc, fmt.Sprintf("日内最高 %+.2f%%（%s）、最低 %+.2f%%（%s）", highPct, highTime, lowPct, lowTime))
	if lastAvgPrice > 0 {
		desc = append(desc, fmt.Sprintf("较分时均价 %+.2f%%", aboveVWAP))
	}
	if brokenLimit {
		desc = append(desc, fmt.Sprintf("盘中触及涨停后炸板回落，现较最高点回撤 %.2f 个百分点", pullback))
	} else if hitLimit {
		desc = append(desc, "封住涨停板")
	} else if pullback >= 3.0 {
		desc = append(desc, fmt.Sprintf("盘中明显冲高回落（较最高点回撤 %.2f 个百分点）", pullback))
	} else if rebound >= 3.0 {
		desc = append(desc, fmt.Sprintf("盘中探底回升（较最低点反弹 %.2f 个百分点）", rebound))
	}
	if morningClose > 0 {
		amPct := round2((morningClose - prevClose) / prevClose * 100)
		if lastPct-amPct >= 1.5 {
			desc = append(desc, fmt.Sprintf("午后走强（午盘 %+.2f%% → 最新 %+.2f%%）", amPct, lastPct))
		} else if amPct-lastPct >= 1.5 {
			desc = append(desc, fmt.Sprintf("午后走弱（午盘 %+.2f%% → 最新 %+.2f%%）", amPct, lastPct))
		}
	}

	return &IntradaySummary{
		PointsCount:         len(points),
		LimitUpPct:          limitPct,
		HitLimitUp:          hitLimit,
		BrokenLimitUp:       brokenLimit,
		PullbackFromHighPct: pullback,
		ReboundFromLowPct:   rebound,
		VWAP:                round2(lastAvgPrice),
		AboveVWAPPct:        aboveVWAP,
		Summary:             strings.Join(desc, "；"),
	}
}

func shortClock(ts string) string {
	if _, clock, ok := strings.Cut(ts, " "); ok && len(clock) >= 5 {
		return clock[:5]
	}
	return ts
}
