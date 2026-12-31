package market

import (
	"context"
)

// FetchIndicesWithDate 优先通过同花顺扶摇（若已配置），否则通过腾讯接口拉取四大宽基指数及交易所权威最新交易日（YYYY-MM-DD）。
func (c *Client) FetchIndicesWithDate(ctx context.Context) ([]IndexQuote, string, error) {
	if c.HasFuyao() {
		if list, tradeDate, err := c.fuyaoFetchIndices(ctx); err == nil && len(list) > 0 {
			return list, tradeDate, nil
		}
	}
	return c.FetchTencentIndicesQuick(ctx)
}

// FetchIndices 单次请求拉取上证、深证、创业板、科创 50 四大宽基指数实时行情。
func (c *Client) FetchIndices(ctx context.Context) ([]IndexQuote, error) {
	indices, _, err := c.FetchIndicesWithDate(ctx)
	return indices, err
}
