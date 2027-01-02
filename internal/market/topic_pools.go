package market

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/infra"
)

type cachedTopicPools struct {
	tradeDate string           // 该组专题名单所属交易日
	bundle    *TopicPoolBundle // 最近一次完整读取的专题名单和情绪指标
	expiresAt time.Time        // 专题名单缓存的截止时间
}

type cachedPoolStocks struct {
	items     []PoolStock // 完整名单或排行中的证券列表
	expiresAt time.Time   // 当前名单缓存的截止时间
}

type cachedBreadth struct {
	breadth   *MarketBreadth // 已缓存的全市场情绪池快照
	expiresAt time.Time      // 缓存过期时间
}

// fetchMarketBreadth 已配置扶摇时仅从扶摇拉取官方涨停统计，未配置时回退东方财富涨停/炸板/跌停池并短周期缓存。
func (c *Client) fetchMarketBreadth(ctx context.Context, tradeDate string, indices []IndexQuote) (*MarketBreadth, error) {
	dateCompact := strings.ReplaceAll(tradeDate, "-", "")
	now := ShanghaiNow()
	c.mu.Lock()
	if cached, ok := c.breadCache[dateCompact]; ok && now.Before(cached.expiresAt) {
		b := *cached.breadth
		c.mu.Unlock()
		return &b, nil
	}
	c.mu.Unlock()

	if c.FuyaoConfigured() {
		if !c.HasFuyao() {
			return nil, errors.New("扶摇涨停统计暂不可用")
		}
		bundle, err := c.fuyaoFetchTopicPools(ctx, tradeDate, indices)
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.Breadth == nil {
			return nil, errors.New("扶摇涨停统计数据为空")
		}
		c.mu.Lock()
		c.breadCache[dateCompact] = cachedBreadth{breadth: bundle.Breadth, expiresAt: now.Add(60 * time.Second)}
		c.mu.Unlock()
		return bundle.Breadth, nil
	}

	bundle, err := c.tdxFetchAllMarketTopicPools(ctx, tradeDate, indices)
	if err != nil {
		return nil, err
	}
	if bundle == nil || bundle.Breadth == nil {
		return nil, errors.New("纯免费模式全市场情绪统计为空")
	}
	c.mu.Lock()
	c.breadCache[dateCompact] = cachedBreadth{breadth: bundle.Breadth, expiresAt: now.Add(60 * time.Second)}
	c.mu.Unlock()
	return bundle.Breadth, nil
}

// TopicPoolBundle 聚合当日全市场情绪统计以及涨停、炸板、强势股完整名单，供看板初筛复用。
type TopicPoolBundle struct {
	Breadth       *MarketBreadth // 全市场涨停/炸板/跌停情绪统计
	LimitUpStocks []PoolStock    // 当日涨停池完整标的列表
	BrokenStocks  []PoolStock    // 当日炸板池标的列表
	StrongStocks  []PoolStock    // 当日强势股/近期连板活跃池标的列表
}

// FetchTopicPools 配置扶摇时调用扶摇官方涨停/炸板/跌停与统计接口；纯免费模式由通达信 TCP 全市场快照精准自算。
func (c *Client) FetchTopicPools(ctx context.Context, tradeDate string, indices []IndexQuote) (*TopicPoolBundle, error) {
	if c.FuyaoConfigured() {
		if !c.HasFuyao() {
			return nil, errors.New("扶摇涨停情绪池暂不可用")
		}
		bundle, err := c.fuyaoFetchTopicPools(ctx, tradeDate, indices)
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.Breadth == nil {
			return nil, errors.New("扶摇涨停情绪池数据为空")
		}
		return bundle, nil
	}
	return c.tdxFetchAllMarketTopicPools(ctx, tradeDate, indices)
}

// FetchTopicPoolsByDate 并行查询指定交易日的完整涨停池和炸板池，任一名单失败则返回错误。
func (c *Client) FetchTopicPoolsByDate(ctx context.Context, date string) (*TopicPoolBundle, error) {
	results, _ := infra.RunBatch(ctx, infra.BatchOptions{Name: "dated_topic_pools", Workers: 2, Quiet: true, FailFast: true},
		[]string{"zt", "zb"}, func(kind string, _ int) string { return kind },
		func(ctx context.Context, kind string) ([]PoolStock, error) {
			return c.FetchTopicPoolByDate(ctx, date, kind)
		})
	for _, result := range results {
		if result.Err != nil {
			return nil, result.Err
		}
	}
	return &TopicPoolBundle{LimitUpStocks: results[0].Value, BrokenStocks: results[1].Value}, nil
}

// FetchTopicPoolByDate 查询单个完整名单，以便缺哪个历史池只补哪个。
func (c *Client) FetchTopicPoolByDate(ctx context.Context, date, kind string) ([]PoolStock, error) {
	day, err := time.ParseInLocation(time.DateOnly, date, ShanghaiNow().Location())
	if err != nil || day.Format(time.DateOnly) != date || (kind != "zt" && kind != "zb") {
		return nil, errors.New("票池类型或交易日无效")
	}
	key := date + ":" + kind
	now := ShanghaiNow()
	c.mu.Lock()
	cached := c.datedTopicCache[key]
	c.mu.Unlock()
	if now.Before(cached.expiresAt) {
		c.metrics.Observe(ctx, infra.CallObservation{Provider: "market", Endpoint: kind + "_pool", Target: date, Cached: true})
		return cached.items, nil
	}

	var items []PoolStock
	if c.FuyaoConfigured() {
		if !c.HasFuyao() {
			return nil, fmt.Errorf("%s %s 名单暂不可用", date, kind)
		}
		items, err = c.fuyaoDatedTopicPool(ctx, day, kind)
		if err != nil {
			// 上游错误正文可能含诊断数据；仅保留日期和池类型。
			return nil, fmt.Errorf("%s %s 名单暂不可用", date, kind)
		}
	} else {
		return nil, fmt.Errorf("%s %s 名单需配置扶摇或全市场收盘快照", date, kind)
	}
	ttl := 25 * time.Second
	c.mu.Lock()
	if c.datedTopicCache == nil {
		c.datedTopicCache = make(map[string]cachedPoolStocks)
	}
	for oldKey, old := range c.datedTopicCache {
		if !now.Before(old.expiresAt) {
			delete(c.datedTopicCache, oldKey)
		}
	}
	c.datedTopicCache[key] = cachedPoolStocks{items: items, expiresAt: now.Add(ttl)}
	c.mu.Unlock()
	return items, nil
}

// collectTopicPages 校验分页完整性，防止缺页或重复股票造成错误断板。
func collectTopicPages(fetch func(page int) ([]PoolStock, int, error)) ([]PoolStock, error) {
	items := []PoolStock{}
	seen := map[string]bool{}
	expected := -1
	for page := 1; page <= 100; page++ {
		list, total, err := fetch(page)
		if err != nil {
			return nil, err
		}
		if expected < 0 {
			expected = total
		}
		if expected != total || len(items)+len(list) > total || (len(list) == 0 && len(items) < total) {
			return nil, errors.New("票池分页不完整")
		}
		for _, stock := range list {
			if stock.Code == "" || seen[stock.Code] {
				return nil, errors.New("票池分页包含无效或重复股票")
			}
			items = append(items, stock)
			seen[stock.Code] = true
		}
		if len(items) == total {
			return items, nil
		}
	}
	return nil, errors.New("票池页数超限")
}
