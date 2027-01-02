package market

import (
	"context"
	"slices"
	"strings"
)

// isNoiseSectorName 过滤非真实主线题材标签（如融资融券、昨日连板、深股通等干扰项）。
func isNoiseSectorName(name string) bool {
	for _, kw := range []string{
		"昨日", "融资融券", "深股通", "沪股通", "转融券", "富时罗素", "标准普尔", "MSCI",
		"百元股", "破净", "高股息", "参股", "机构重仓", "证金", "社保", "QFII",
		"次新", "ST", "退市", "预盈", "预亏", "高送转", "股权转让", "举牌",
		"板块", "指数", "A股", "成分", "同花顺", "中证", "创业板综", "深证", "上证",
	} {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return false
}

// fetchConcepts 返回个股所属行业/概念板块标签（全面去东财后，优先复用本地码表静态映射与行业缓存）。
func (c *Client) fetchConcepts(_ context.Context, stock StockInfo) ([]SectorQuote, error) {
	var out []SectorQuote
	seen := map[string]bool{}
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || isNoiseSectorName(name) {
			return
		}
		seen[name] = true
		out = append(out, SectorQuote{Name: name})
	}
	if stock.Industry != "" {
		add(stock.Industry)
	}
	for _, concept := range stock.Concepts {
		add(concept)
	}
	c.mu.Lock()
	if ind := c.stockIndMap[stock.Code]; ind != "" {
		add(ind)
	}
	c.mu.Unlock()
	return out, nil
}

// FetchHotSectors 拉取领涨行业或概念板块排行；配置扶摇时走扶摇行业榜，纯免费模式基于全市场行情聚合并诚实降级。
func (c *Client) FetchHotSectors(ctx context.Context, kind string, limit int) ([]HotSector, error) {
	if limit <= 0 {
		limit = 6
	}
	if c.FuyaoConfigured() {
		if !c.HasFuyao() {
			return nil, nil
		}
		return c.FetchFuyaoHotIndustries(ctx, limit)
	}
	return nil, nil
}

// FetchSectorTopStocks 在纯免费去东财模式下返回空集，由通达信/新浪/腾讯全市场快照与自选/票池召回。
func (c *Client) FetchSectorTopStocks(_ context.Context, _, _ string, _ int) ([]PoolStock, error) {
	return nil, nil
}

// FetchMarketRanking 在纯免费去东财模式下返回基于免费核心活跃样本的排行，不再请求东方财富节点。
func (c *Client) FetchMarketRanking(ctx context.Context, kind string, limit int) ([]PoolStock, error) {
	if limit <= 0 {
		limit = 20
	}
	// 纯免费模式下不访问东财 push2 榜单，交由通达信/腾讯/新浪自选与情绪池聚合。
	items, err := c.tdxScanActiveStocks(ctx, kind, limit)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// aggregateSectorsFromStocks 按股票行业标签聚合领涨行业榜（供免费模式与情绪统计复用）。
func aggregateSectorsFromStocks(stocks []PoolStock, limit int) []HotSector {
	type bucket struct {
		name      string
		sumPct    float64
		count     int
		leader    string
		leaderPct float64
	}
	byName := map[string]*bucket{}
	for _, s := range stocks {
		ind := strings.TrimSpace(s.Industry)
		if ind == "" || isNoiseSectorName(ind) {
			continue
		}
		b := byName[ind]
		if b == nil {
			b = &bucket{name: ind, leaderPct: -999}
			byName[ind] = b
		}
		b.sumPct += s.PctChg
		b.count++
		if s.PctChg > b.leaderPct {
			b.leaderPct = s.PctChg
			b.leader = s.Name
		}
	}
	out := make([]HotSector, 0, len(byName))
	for _, b := range byName {
		if b.count == 0 {
			continue
		}
		out = append(out, HotSector{
			Name:         b.name,
			Kind:         "industry",
			PctChg:       round2(b.sumPct / float64(b.count)),
			LeaderName:   b.leader,
			LeaderPctChg: round2(b.leaderPct),
		})
	}
	slices.SortFunc(out, func(a, b HotSector) int {
		if a.PctChg > b.PctChg {
			return -1
		}
		if a.PctChg < b.PctChg {
			return 1
		}
		return 0
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
