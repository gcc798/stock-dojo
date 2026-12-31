package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

type cachedLHBBoard struct {
	byCode    map[string][]DragonTigerItem // 按证券代码索引的近期龙虎榜记录
	seeds     []PoolStock                  // 由龙虎榜生成的看板候选
	expiresAt time.Time                    // 该批龙虎榜缓存的截止时间
}

// fuyaoFetchDragonTiger 从同花顺官方全市场龙虎榜接口按 5 分钟缓存批量查询单只股票龙虎榜记录，多股共享 1 次请求。
func (c *Client) fuyaoFetchDragonTiger(ctx context.Context, code string) ([]DragonTigerItem, error) {
	code = ExtractCode(code)
	if code == "" {
		return nil, nil
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.lhbBoardCache != nil && now.Before(c.lhbBoardCache.expiresAt) {
		items := c.lhbBoardCache.byCode[code]
		c.mu.Unlock()
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "dragon_tiger_list",
			Target:   code,
			Cached:   true,
		})
		return items, nil
	}
	c.mu.Unlock()

	raw, err := c.fuyaoGet(ctx, "dragon_tiger_list", "all", "/api/a-share/special-data/dragon-tiger-list?board_type=all")
	if err != nil {
		return nil, err
	}
	var data struct {
		TradeDate  string `json:"trade_date"` // 对应上海市场的交易日
		StockItems []struct {
			Ticker      string  `json:"ticker"`       // 供应商原始证券代码
			Name        string  `json:"name"`         // 对象名称或证券简称
			Change      float64 `json:"change"`       // 上游行情涨跌幅
			Amount      float64 `json:"amount"`       // 上游成交额，进入领域对象前归一化单位
			NetValue    float64 `json:"net_value"`    // 供应商返回的资金净买额
			BuyValue    float64 `json:"buy_value"`    // 供应商返回的买入成交金额
			LimitReason string  `json:"limit_reason"` // 标的触及涨停的供应商解释
			RangeDays   int     `json:"range_days"`   // 统计查询覆盖的历史天数
		} `json:"stock_items"` // 该批次返回的证券明细
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	byCode := make(map[string][]DragonTigerItem, len(data.StockItems))
	seenSeed := map[string]bool{}
	var seeds []PoolStock
	for _, it := range data.StockItems {
		tk := ExtractCode(it.Ticker)
		if tk == "" {
			continue
		}
		reason := strings.TrimSpace(it.LimitReason)
		firstReason := reason
		if first, _, ok := strings.Cut(reason, "+"); ok && strings.TrimSpace(first) != "" {
			firstReason = strings.TrimSpace(first)
		}
		if reason == "" {
			if it.RangeDays == 3 {
				reason = "3日龙虎榜上榜"
			} else {
				reason = "当日龙虎榜上榜"
			}
		}
		byCode[tk] = append(byCode[tk], DragonTigerItem{
			TradeDate:   data.TradeDate,
			Reason:      reason,
			NetBuyWan:   round2(it.NetValue / 1e4),
			BuyTotalWan: round2(it.BuyValue / 1e4),
		})
		if !seenSeed[tk] {
			seenSeed[tk] = true
			seeds = append(seeds, PoolStock{
				Code:        tk,
				Market:      MarketPrefix(tk),
				Name:        strings.TrimSpace(it.Name),
				PctChg:      round2(it.Change * 100),
				AmountYi:    round2(it.Amount / 1e8),
				MainFlowWan: round2(it.NetValue / 1e4),
				SectorName:  firstReason,
				Sources:     []string{"fuyao_lhb"},
			})
		}
	}
	c.mu.Lock()
	c.lhbBoardCache = &cachedLHBBoard{byCode: byCode, seeds: seeds, expiresAt: now.Add(5 * time.Minute)}
	c.mu.Unlock()
	return byCode[code], nil
}

// FetchFuyaoDragonTigerSeeds 拉取同花顺官方龙虎榜上榜活跃股作为看板种子池，并同步预热 5 分钟龙虎榜缓存。
func (c *Client) FetchFuyaoDragonTigerSeeds(ctx context.Context) ([]PoolStock, error) {
	if !c.HasFuyao() {
		return nil, nil
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.lhbBoardCache != nil && now.Before(c.lhbBoardCache.expiresAt) {
		out := slices.Clone(c.lhbBoardCache.seeds)
		c.mu.Unlock()
		return out, nil
	}
	c.mu.Unlock()
	if _, err := c.fuyaoFetchDragonTiger(ctx, "000001"); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lhbBoardCache == nil {
		return nil, nil
	}
	return slices.Clone(c.lhbBoardCache.seeds), nil
}

// fuyaoFetchNews 并发拉取同花顺官方个股公告与分时新闻资讯。
func (c *Client) fuyaoFetchNews(ctx context.Context, stock StockInfo) ([]NewsItem, error) {
	ths := FuyaoTHSCode(stock.Code, stock.Market)
	if ths == "" {
		return nil, errors.New("无效股票代码")
	}
	type newsReq struct {
		tag  string // 资讯请求的观测指标名称
		path string // 扶摇资讯端点路径及参数
	}
	reqs := []newsReq{
		{tag: "stock_notices", path: fmt.Sprintf("/api/news/notice/list?thscode=%s&ctime=0&limit=4&classify=all", url.QueryEscape(ths))},
		{tag: "stock_timeline_news", path: fmt.Sprintf("/api/news/stock/timeline-list?thscode=%s&offset=first&size=4", url.QueryEscape(ths))},
	}
	res, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_stock_news", Workers: 2, Quiet: true},
		reqs,
		func(r newsReq, _ int) string { return r.tag + ":" + stock.Code },
		func(taskCtx context.Context, r newsReq) (json.RawMessage, error) {
			return c.fuyaoGet(taskCtx, r.tag, stock.Code, r.path)
		},
	)

	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	seen := map[string]bool{}
	var merged []NewsItem

	if res[0].Err == nil {
		var data struct {
			Items []struct {
				Title string `json:"title"` // 资讯、资料或对话的显示标题
				Date  string `json:"date"`  // 该条记录所属的日期或发布时间
			} `json:"items"` // 同一业务返回的条目列表
		}
		if json.Unmarshal(res[0].Value, &data) == nil {
			for _, it := range data.Items {
				title := strings.TrimSpace(it.Title)
				if title == "" || seen[title] {
					continue
				}
				seen[title] = true
				merged = append(merged, NewsItem{Title: title, PublishedAt: strings.TrimSpace(it.Date), Kind: "公告"})
			}
		}
	}

	if res[1].Err == nil {
		var data struct {
			Items []struct {
				Title         string `json:"title"`           // 资讯、资料或对话的显示标题
				PublishTimeMS int64  `json:"publish_time_ms"` // 资讯发布时间戳，单位毫秒
			} `json:"items"` // 同一业务返回的条目列表
		}
		if json.Unmarshal(res[1].Value, &data) == nil {
			for _, it := range data.Items {
				title := strings.TrimSpace(it.Title)
				if title == "" || seen[title] {
					continue
				}
				seen[title] = true
				pub := ""
				if it.PublishTimeMS > 0 {
					pub = time.UnixMilli(it.PublishTimeMS).In(tz).Format("2006-01-02")
				}
				merged = append(merged, NewsItem{Title: title, PublishedAt: pub, Kind: "资讯"})
			}
		}
	}

	if len(merged) > 6 {
		merged = merged[:6]
	}
	if len(merged) == 0 && res[0].Err != nil && res[1].Err != nil {
		return nil, res[0].Err
	}
	return merged, nil
}
