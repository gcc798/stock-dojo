package market

import "context"

// FetchTencentBatchQuotesQuick 直接通过腾讯免费批量接口拉取多只股票最新价、涨跌幅、换手、量比与成交额（0 扶摇配额消耗，供 5s/10s 极速自刷使用）。
func (c *Client) FetchTencentBatchQuotesQuick(ctx context.Context, codes []string) (map[string]PoolStock, error) {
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
	out := make(map[string]PoolStock, len(cleaned))
	for i := 0; i < len(cleaned); i += batchQuoteChunkSize {
		end := min(i+batchQuoteChunkSize, len(cleaned))
		list, err := c.fetchTencentBatchQuotes(ctx, cleaned[i:end])
		if err != nil {
			if len(out) == 0 {
				return nil, err
			}
			continue
		}
		for _, item := range list {
			out[item.Code] = item
		}
	}
	return out, nil
}
