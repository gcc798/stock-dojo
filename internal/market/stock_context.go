package market

import (
	"context"

	"stock-dojo/internal/utils"
)

func (c *Client) fetchDragonTiger(ctx context.Context, code string) ([]DragonTigerItem, error) {
	if c.HasFuyao() {
		if items, err := c.fuyaoFetchDragonTiger(ctx, code); err == nil {
			return items, nil
		}
	}
	return c.fetchEMDragonTiger(ctx, code)
}

func (c *Client) fetchNews(ctx context.Context, stock StockInfo) ([]NewsItem, error) {
	if c.HasFuyao() {
		if items, err := c.fuyaoFetchNews(ctx, stock); err == nil && len(items) > 0 {
			return items, nil
		}
	}
	return c.fetchEMNews(ctx, stock)
}

// FetchAuxContext 为大师深度研判并发补拉单只股票的近期龙虎榜与公告资讯（允许部分缺失）。
func (c *Client) FetchAuxContext(ctx context.Context, stock StockInfo) ([]DragonTigerItem, []NewsItem) {
	type auxItem struct {
		lhb  []DragonTigerItem // 近期龙虎榜记录
		news []NewsItem        // 个股新闻与公告
	}
	res, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "stock_aux", Workers: 2, Quiet: true},
		[]string{"lhb", "news"},
		func(k string, _ int) string { return k + ":" + stock.Code },
		func(taskCtx context.Context, k string) (auxItem, error) {
			if k == "lhb" {
				lhb, err := c.fetchDragonTiger(taskCtx, stock.Code)
				return auxItem{lhb: lhb}, err
			}
			news, err := c.fetchNews(taskCtx, stock)
			return auxItem{news: news}, err
		},
	)
	return res[0].Value.lhb, res[1].Value.news
}
