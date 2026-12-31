package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

// fuyaoFetchTopicPools 并发调用同花顺官方涨停统计、涨停池（含涨停原因与封单）、炸板池与跌停池，带 25 秒短缓存保护高频刷新配额。
func (c *Client) fuyaoFetchTopicPools(ctx context.Context, tradeDate string, indices []IndexQuote) (*TopicPoolBundle, error) {
	now := ShanghaiNow()
	c.mu.Lock()
	if c.topicPoolCache != nil && now.Before(c.topicPoolCache.expiresAt) && (tradeDate == "" || c.topicPoolCache.tradeDate == tradeDate) {
		bundle := *c.topicPoolCache.bundle
		c.mu.Unlock()
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "limit_up_pool",
			Target:   "cache",
			Cached:   true,
		})
		return &bundle, nil
	}
	c.mu.Unlock()

	// 省略 date / date_ms 时由扶摇服务端自动使用最近有效交易日，避免周末或本地时钟偏差查空。
	type task struct {
		tag  string
		path string
	}
	tasks := []task{
		{tag: "limit_up_stats", path: "/api/a-share/special-data/limit-up-statistics"},
		{tag: "limit_up_pool", path: "/api/a-share/special-data/limit-up-pool?page=1&size=120&sort_field=continue_day_cnt&sort_dir=desc"},
		{tag: "limit_break_pool", path: "/api/a-share/special-data/limit-break-pool?page=1&size=60&sort_field=turnover&sort_dir=desc"},
		{tag: "limit_down_pool", path: "/api/a-share/special-data/limit-down-pool?page=1&size=30&sort_field=last_limit_time&sort_dir=desc"},
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_topic_pools", Workers: 4, Quiet: true},
		tasks,
		func(t task, _ int) string { return t.tag },
		func(taskCtx context.Context, t task) (json.RawMessage, error) {
			return c.fuyaoGet(taskCtx, t.tag, "latest", t.path)
		},
	)

	var (
		ztCount, zbCount, dtCount, maxLBC int
		brokenRate                        float64
		realTradeDate                     = tradeDate
		leaders                           []string
		ztStocks, zbStocks                []PoolStock
		statsLoaded, poolLoaded           bool
	)

	// 1：解析涨停统计（官方直接返回准确封板率、打开家数、连板高度与权威交易日）。
	if results[0].Err == nil {
		var stats struct {
			TradeDate      string   `json:"trade_date"`
			SealRate       *float64 `json:"seal_rate"`
			OpenStockCount int      `json:"open_stock_count"`
			LimitUpCount   int      `json:"limit_up_stock_count"`
			ExactBoards    []struct {
				BoardNum   int `json:"board_num"`
				StockCount int `json:"stock_count"`
			} `json:"exact_boards"`
		}
		if json.Unmarshal(results[0].Value, &stats) == nil {
			statsLoaded = true
			if stats.TradeDate != "" {
				realTradeDate = stats.TradeDate
			}
			ztCount = stats.LimitUpCount
			zbCount = stats.OpenStockCount
			if stats.SealRate != nil && *stats.SealRate >= 0 && *stats.SealRate <= 1 {
				brokenRate = round2((1 - *stats.SealRate) * 100)
			}
			for _, b := range stats.ExactBoards {
				if b.StockCount > 0 && b.BoardNum > maxLBC {
					maxLBC = b.BoardNum
				}
			}
		}
	}

	// 2：解析涨停股票池（含同花顺独有的涨停原因 limit_up_reason、封单额、首次封板时间与连板数）。
	if results[1].Err == nil {
		var pool struct {
			Pagination struct {
				Total int `json:"total"`
			} `json:"pagination"`
			Item []struct {
				Ticker           string  `json:"ticker"`
				Name             string  `json:"name"`
				IsST             bool    `json:"is_st"`
				LastPrice        float64 `json:"last_price"`
				PctChg           float64 `json:"price_change_ratio_pct"`
				LimitUpTime      string  `json:"limit_up_time"`
				OpenTimes        *int    `json:"open_times"`
				LimitUpReason    *string `json:"limit_up_reason"`
				ContinueDayText  string  `json:"continue_day_text"`
				ContinueDayCount int     `json:"continue_day_cnt"`
				SealMoney        float64 `json:"seal_money"`
			} `json:"item"`
		}
		if json.Unmarshal(results[1].Value, &pool) == nil {
			poolLoaded = true
			if !statsLoaded && pool.Pagination.Total > 0 {
				ztCount = pool.Pagination.Total
			}
			for _, it := range pool.Item {
				code := ExtractCode(it.Ticker)
				if code == "" {
					continue
				}
				reason := ""
				if it.LimitUpReason != nil {
					reason = strings.TrimSpace(*it.LimitUpReason)
					// 涨停原因可能包含“+”拼接多个概念，取首个核心主线标签作为板块展示名。
					if first, _, ok := strings.Cut(reason, "+"); ok && strings.TrimSpace(first) != "" {
						reason = strings.TrimSpace(first)
					}
				}
				lbc := it.ContinueDayCount
				if lbc > maxLBC {
					maxLBC = lbc
				}
				if len(leaders) < 4 && lbc >= 2 {
					label := fmt.Sprintf("%s(%d板", strings.TrimSpace(it.Name), lbc)
					if reason != "" {
						label += "/" + reason
					}
					leaders = append(leaders, label+")")
				}
				openCnt := 0
				if it.OpenTimes != nil {
					openCnt = *it.OpenTimes
				}
				prev := 0.0
				if it.LastPrice > 0 && it.PctChg > -99 {
					prev = round2(it.LastPrice / (1 + it.PctChg/100))
				}
				ztStocks = append(ztStocks, PoolStock{
					Code:              code,
					Market:            MarketPrefix(code),
					Name:              strings.TrimSpace(it.Name),
					Price:             round2(it.LastPrice),
					PrevClose:         prev,
					PctChg:            round2(it.PctChg),
					Industry:          reason,
					SectorName:        reason,
					ConsecutiveBoards: lbc,
					SealAmountYi:      round2(it.SealMoney / 1e8),
					FirstSealTime:     strings.TrimSpace(it.LimitUpTime),
					BrokenCount:       openCnt,
					IsLimitUp:         true,
					IsST:              it.IsST,
					Sources:           []string{"zt_pool", "fuyao"},
				})
			}
		}
	}

	// 3：解析炸板池。
	if results[2].Err == nil {
		var pool struct {
			Pagination struct {
				Total int `json:"total"`
			} `json:"pagination"`
			Item []struct {
				Ticker        string  `json:"ticker"`
				Name          string  `json:"name"`
				LastPrice     float64 `json:"last_price"`
				PctChg        float64 `json:"price_change_ratio_pct"`
				OpenTimes     int     `json:"open_times"`
				FirstSealTime *string `json:"first_seal_time"`
				TurnoverPct   float64 `json:"turnover_ratio_pct"`
				Turnover      float64 `json:"turnover"`
			} `json:"item"`
		}
		if json.Unmarshal(results[2].Value, &pool) == nil {
			if !statsLoaded {
				zbCount = pool.Pagination.Total
			}
			for _, it := range pool.Item {
				code := ExtractCode(it.Ticker)
				if code == "" {
					continue
				}
				firstSeal := ""
				if it.FirstSealTime != nil {
					firstSeal = strings.TrimSpace(*it.FirstSealTime)
				}
				prev := 0.0
				if it.LastPrice > 0 && it.PctChg > -99 {
					prev = round2(it.LastPrice / (1 + it.PctChg/100))
				}
				zbStocks = append(zbStocks, PoolStock{
					Code:          code,
					Market:        MarketPrefix(code),
					Name:          strings.TrimSpace(it.Name),
					Price:         round2(it.LastPrice),
					PrevClose:     prev,
					PctChg:        round2(it.PctChg),
					Turnover:      round2(it.TurnoverPct),
					AmountYi:      round2(it.Turnover / 1e8),
					FirstSealTime: firstSeal,
					BrokenCount:   it.OpenTimes,
					IsBrokenBoard: true,
					Sources:       []string{"zb_pool", "fuyao"},
				})
			}
		}
	}

	// 4：解析跌停家数。
	if results[3].Err == nil {
		var pool struct {
			Pagination struct {
				Total int `json:"total"`
			} `json:"pagination"`
		}
		if json.Unmarshal(results[3].Value, &pool) == nil {
			dtCount = pool.Pagination.Total
		}
	}

	if !statsLoaded && !poolLoaded {
		return nil, errors.New("扶摇涨停情绪池暂不可用")
	}
	if brokenRate == 0 && ztCount+zbCount > 0 {
		brokenRate = round2(float64(zbCount) / float64(ztCount+zbCount) * 100)
	}
	totalYi := 0.0
	for _, idx := range indices {
		if idx.Code == "000001" || idx.Code == "399001" {
			totalYi += idx.AmountYi
		}
	}
	bundle := &TopicPoolBundle{
		Breadth: &MarketBreadth{
			TradeDate:        realTradeDate,
			LimitUpCount:     ztCount,
			BrokenBoardCount: zbCount,
			LimitDownCount:   dtCount,
			BrokenRatePct:    brokenRate,
			MaxConsecutive:   maxLBC,
			HighLeaders:      leaders,
			TotalAmountYi:    round2(totalYi),
		},
		LimitUpStocks: ztStocks,
		BrokenStocks:  zbStocks,
	}
	ttl := 25 * time.Second
	if SessionState(now) == "盘后收盘" {
		ttl = 5 * time.Minute
	}
	c.mu.Lock()
	c.topicPoolCache = &cachedTopicPools{
		tradeDate: realTradeDate,
		bundle:    bundle,
		expiresAt: now.Add(ttl),
	}
	c.mu.Unlock()
	cp := *bundle
	return &cp, nil
}

// fuyaoDatedTopicPool 按上海零点时间戳分页拉完整名单，截断或重复页交由备源处理。
func (c *Client) fuyaoDatedTopicPool(ctx context.Context, date time.Time, kind string) ([]PoolStock, error) {
	endpoint := "limit-up-pool"
	if kind == "zb" {
		endpoint = "limit-break-pool"
	}
	const pageSize = 200
	return collectTopicPages(func(page int) ([]PoolStock, int, error) {
		path := fmt.Sprintf("/api/a-share/special-data/%s?date_ms=%d&page=%d&size=%d", endpoint, date.UnixMilli(), page, pageSize)
		raw, err := c.fuyaoGet(ctx, strings.ReplaceAll(endpoint, "-", "_"), date.Format(time.DateOnly), path)
		if err != nil {
			return nil, 0, err
		}
		var data struct {
			Pagination *struct {
				Total int `json:"total"`
			} `json:"pagination"`
			Item []struct {
				Ticker      string  `json:"ticker"`
				Name        string  `json:"name"`
				IsST        bool    `json:"is_st"`
				Price       float64 `json:"last_price"`
				Pct         float64 `json:"price_change_ratio_pct"`
				Boards      int     `json:"continue_day_cnt"`
				TurnoverPct float64 `json:"turnover_ratio_pct"`
				Amount      float64 `json:"turnover"`
				SealMoney   float64 `json:"seal_money"`
				LimitTime   string  `json:"limit_up_time"`
				FirstSeal   string  `json:"first_seal_time"`
				Reason      string  `json:"limit_up_reason"`
				OpenTimes   int     `json:"open_times"`
			} `json:"item"`
		}
		if err := json.Unmarshal(raw, &data); err != nil || data.Pagination == nil {
			return nil, 0, errors.New("扶摇票池响应缺少有效分页数据")
		}
		items := make([]PoolStock, 0, len(data.Item))
		for _, item := range data.Item {
			code := ExtractCode(item.Ticker)
			sector, _, _ := strings.Cut(item.Reason, "+")
			firstSeal := item.FirstSeal
			if firstSeal == "" {
				firstSeal = item.LimitTime
			}
			items = append(items, PoolStock{
				Code: code, Market: MarketPrefix(code), Name: strings.TrimSpace(item.Name),
				Price: item.Price, PctChg: item.Pct, Turnover: item.TurnoverPct, AmountYi: item.Amount / 1e8,
				ConsecutiveBoards: item.Boards, SealAmountYi: item.SealMoney / 1e8, FirstSealTime: firstSeal,
				BrokenCount: item.OpenTimes, SectorName: strings.TrimSpace(sector), TopicReason: strings.TrimSpace(item.Reason),
				IsST: item.IsST, IsLimitUp: kind == "zt", IsBrokenBoard: kind == "zb", Sources: []string{kind, "fuyao"},
			})
		}
		return items, data.Pagination.Total, nil
	})
}

func (c *Client) fuyaoTradingDates(ctx context.Context) []string {
	raw, err := c.fuyaoGet(ctx, "trading_days", "a_share", "/api/a-share/calendar/trading-days")
	if err != nil {
		return nil
	}
	var data struct {
		Items []struct {
			Date string `json:"date"`
		} `json:"item"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	var dates []string
	for _, item := range data.Items {
		if date := parseCompactDate(item.Date); date != "" {
			dates = append(dates, date)
		}
	}
	return dates
}
