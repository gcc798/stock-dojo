package market

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"stock-dojo/internal/utils"
)

const batchQuoteChunkSize = 50 // 单次批量报价接口最多合并的股票数量

// fetchSnapshotQuote 保留个股快照在仅使用免费源时的东财单股兜底。
func (c *Client) fetchSnapshotQuote(ctx context.Context, stock StockInfo) (LiveQuote, string, error) {
	quotes, err := c.QueryQuotes(ctx, []string{stock.Code}, true)
	quote := quotes[stock.Code]
	if quote.Price <= 0 && !c.FuyaoConfigured() {
		return c.fetchEMQuote(ctx, stock)
	}
	return quote.LiveQuote(), quote.Industry, err
}

func (c *Client) fetchBatchQuotes(ctx context.Context, codes []string, enrich bool) (map[string]PoolStock, error) {
	cleaned := make([]string, 0, len(codes))
	seen := map[string]bool{}
	for _, raw := range codes {
		code := ExtractCode(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		cleaned = append(cleaned, code)
	}
	if len(cleaned) == 0 {
		return map[string]PoolStock{}, nil
	}

	chunks := make([][]string, 0, (len(cleaned)+batchQuoteChunkSize-1)/batchQuoteChunkSize)
	for i := 0; i < len(cleaned); i += batchQuoteChunkSize {
		end := min(i+batchQuoteChunkSize, len(cleaned))
		chunks = append(chunks, cleaned[i:end])
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "batch_quotes", Workers: min(4, len(chunks)), Quiet: len(chunks) == 1},
		chunks,
		func(chunk []string, idx int) string { return fmt.Sprintf("chunk_%d(%d)", idx, len(chunk)) },
		func(taskCtx context.Context, chunk []string) ([]PoolStock, error) {
			return c.quoteChunk(taskCtx, chunk, enrich)
		},
	)

	out := make(map[string]PoolStock, len(cleaned))
	var firstErr error
	for _, r := range results {
		if r.Err != nil {
			if firstErr == nil {
				firstErr = r.Err
			}
			continue
		}
		for _, item := range r.Value {
			out[item.Code] = item
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// quoteChunk 按标的选择报价来源，必要时用同日腾讯行情补齐指标。
func (c *Client) quoteChunk(ctx context.Context, codes []string, enrich bool) ([]PoolStock, error) {
	quotes := make(map[string]PoolStock, len(codes))
	// 1：扶摇可用时优先使用其批量快照，剔除明显过期或超前的报价。
	preferTencent := c.FuyaoConfigured()
	if c.HasFuyao() {
		if primary, err := c.fuyaoFetchBatchQuotes(ctx, codes); err == nil {
			quotes = primary
			now := ShanghaiNow()
			for code, q := range quotes {
				if !q.SourceAt.IsZero() && (q.SourceAt.After(now.Add(time.Minute)) ||
					SessionState(now) == "盘中实时" && q.SourceAt.In(now.Location()).Format(time.DateOnly) != now.Format(time.DateOnly)) {
					delete(quotes, code)
				}
			}
		}
	}
	// 2：根据缺失标的和指标确定备源；未配置扶摇时保持东财优先。
	var tencentCodes []string
	var missing []string
	for _, code := range codes {
		q, ok := quotes[code]
		if !ok {
			missing = append(missing, code)
		}
		if !ok || enrich && (q.Turnover == 0 || q.VolumeRatio == 0 || q.PE == 0 || q.MarketCapYi == 0) {
			tencentCodes = append(tencentCodes, code)
		}
	}
	if !preferTencent && len(missing) > 0 {
		c.addEMQuotes(ctx, missing, quotes)
		tencentCodes = slices.DeleteFunc(tencentCodes, func(code string) bool { return quotes[code].Price > 0 })
	}
	if len(tencentCodes) > 0 {
		if items, err := c.fetchTencentBatchQuotes(ctx, tencentCodes); err == nil {
			for _, item := range items {
				q, ok := quotes[item.Code]
				if !ok {
					quotes[item.Code] = item
					continue
				}
				if !item.SourceAt.IsZero() && !q.SourceAt.IsZero() &&
					item.SourceAt.In(ShanghaiNow().Location()).Format(time.DateOnly) == q.SourceAt.In(ShanghaiNow().Location()).Format(time.DateOnly) {
					fillQuoteMetrics(&q, item)
					quotes[item.Code] = q
				}
			}
		}
	}
	// 3：已配置扶摇时由东财补齐腾讯仍未返回的价格。
	if preferTencent {
		missing = slices.DeleteFunc(missing, func(code string) bool { return quotes[code].Price > 0 })
		c.addEMQuotes(ctx, missing, quotes)
	}
	if len(quotes) == 0 {
		return nil, errors.New("未获取有效批量报价")
	}
	out := make([]PoolStock, 0, len(quotes))
	for _, q := range quotes {
		if q.ReceivedAt.IsZero() {
			q.ReceivedAt = ShanghaiNow()
		}
		out = append(out, q)
	}
	return out, nil
}

func (c *Client) addEMQuotes(ctx context.Context, codes []string, out map[string]PoolStock) {
	if len(codes) == 0 {
		return
	}
	if items, err := c.fetchEMBatchQuotes(ctx, codes); err == nil {
		for _, item := range items {
			out[item.Code] = item
		}
	}
}

func fillQuoteMetrics(q *PoolStock, aux PoolStock) {
	if q.Turnover == 0 {
		q.Turnover = aux.Turnover
	}
	if q.VolumeRatio == 0 {
		q.VolumeRatio = aux.VolumeRatio
	}
	if q.PE == 0 {
		q.PE = aux.PE
	}
	if q.MarketCapYi == 0 {
		q.MarketCapYi = aux.MarketCapYi
	}
	q.MetricsSource = aux.QuoteSource
}
