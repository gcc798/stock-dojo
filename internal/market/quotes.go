package market

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// FetchBatchQuotes 批量回源并发布报价，合并相同在途任务，供后台采集补齐必要指标。
func (c *Client) FetchBatchQuotes(ctx context.Context, codes []string) (map[string]PoolStock, error) {
	return c.fetchSharedQuotes(ctx, codes, true)
}

// quoteReuseWindow 同一交易时段允许直接复用报价的最长时间
const quoteReuseWindow = 15 * time.Second

// QuoteStore 持久化最新有效报价，供只读页面和分析工具共享。
type QuoteStore interface {
	LoadQuotes(context.Context, []string) (map[string]PoolStock, error)
	SaveQuotes(context.Context, map[string]PoolStock) error
}

// SetQuoteStore 在服务启动时接入报价存储。
func (c *Client) SetQuoteStore(store QuoteStore) { c.quotes = store }

// LatestQuotes 读取本地报价，不向供应商发请求。
func (c *Client) LatestQuotes(ctx context.Context, codes []string) (map[string]PoolStock, error) {
	if c.quotes == nil || len(codes) == 0 {
		return map[string]PoolStock{}, nil
	}
	return c.quotes.LoadQuotes(ctx, codes)
}

// QueryQuotes 复用同交易时段的短期报价，缺失时按扶摇优先策略定向查询。
func (c *Client) QueryQuotes(ctx context.Context, codes []string, enrich bool) (map[string]PoolStock, error) {
	result, err := c.LatestQuotes(ctx, codes)
	if err != nil || result == nil {
		result = make(map[string]PoolStock)
	}
	now := ShanghaiNow()
	var pending []string
	for _, code := range codes {
		quote := result[code]
		if quote.SourceAt.IsZero() || quote.SourceAt.After(now) || now.Sub(quote.SourceAt) > quoteReuseWindow ||
			quote.SourceAt.In(now.Location()).Format(time.DateOnly) != now.Format(time.DateOnly) ||
			SessionState(quote.SourceAt.In(now.Location())) != SessionState(now) {
			delete(result, code)
			pending = append(pending, code)
		}
	}
	if len(pending) == 0 {
		return result, nil
	}
	latest, err := c.fetchSharedQuotes(ctx, pending, enrich)
	for code, quote := range latest {
		result[code] = quote
	}
	if len(result) > 0 {
		return result, nil
	}
	return result, err
}

// WaitForQuotes 停止新的报价回源并等待共享任务完成。
func (c *Client) WaitForQuotes() { c.quoteTasks.StopAndWait() }

// fetchSharedQuotes 合并相同批次的在途请求，成功后向共享存储发布报价。
func (c *Client) fetchSharedQuotes(ctx context.Context, codes []string, enrich bool) (map[string]PoolStock, error) {
	codes = slices.Clone(codes)
	slices.Sort(codes)
	codes = slices.Compact(codes)
	key := strings.Join(codes, ",")
	if enrich {
		key += ":metrics"
	}
	completed := c.quoteFlights.DoChan(key, func() (any, error) {
		done, ok := c.quoteTasks.Begin()
		if !ok {
			return nil, context.Canceled
		}
		defer done()
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), marketHTTPTimeout*2)
		defer cancel()
		result, err := c.fetchBatchQuotes(fetchCtx, codes, enrich)
		if len(result) > 0 && c.quotes != nil {
			if err := c.quotes.SaveQuotes(fetchCtx, result); err != nil {
				slog.Warn("保存共享报价失败", "error", err)
			}
		}
		return result, err
	})
	select {
	case out := <-completed:
		if out.Val == nil {
			return nil, out.Err
		}
		return out.Val.(map[string]PoolStock), out.Err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// LiveQuote 将共享报价转换成兼容既有个股分析的视图。
func (s PoolStock) LiveQuote() LiveQuote {
	q := LiveQuote{Volume: s.Volume, Price: s.Price, PrevClose: s.PrevClose, Open: s.Open, High: s.High, Low: s.Low,
		PctChg: s.PctChg, OpenPct: s.OpenPct, Turnover: s.Turnover, VolumeRatio: s.VolumeRatio, AmountYi: s.AmountYi,
		Source: s.QuoteSource, SourceAt: s.SourceAt, ReceivedAt: s.ReceivedAt, BatchTime: s.BatchTime}
	now := ShanghaiNow()
	clock := ResolveMarketClock(now, nil)
	if s.SourceAt.IsZero() || s.SourceAt.After(now) {
		q.TimeStatus = "unverified"
		if s.TradeDate != "" {
			q.TradeDate = s.TradeDate
		}
	} else {
		sourceTime := s.SourceAt.In(now.Location())
		rawDate := strings.TrimSpace(s.TradeDate)
		if rawDate == "" {
			rawDate = sourceTime.Format(time.DateOnly)
		}
		q.TradeDate = clock.NormalizeTradeDate(rawDate)
		q.TimeStatus = "current_session"
		if !clock.IsCurrentTradingDayOpen() || q.TradeDate != now.Format(time.DateOnly) || SessionState(sourceTime) != SessionState(now) {
			q.TimeStatus = "previous_session"
		} else if SessionState(now) == "盘中实时" && now.Sub(sourceTime) > 3*time.Minute {
			q.TimeStatus = "delayed"
		}
	}
	if q.PrevClose > 0 {
		if q.High > 0 {
			q.HighPct = round2((q.High/q.PrevClose - 1) * 100)
		}
		if q.Low > 0 {
			q.LowPct = round2((q.Low/q.PrevClose - 1) * 100)
		}
	}
	return q
}
