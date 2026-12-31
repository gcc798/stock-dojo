package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

// 同花顺扶摇（HiThink Finance）官方 API 基础配置常量。
const (
	fuyaoBaseURL             = "https://fuyao.aicubes.cn"
	fuyaoDefaultWorkers      = 4
	fuyaoMinRequestGap       = 60 * time.Millisecond
	fuyaoHistoricalBatchSize = 10 // 官方 historical-batch 单次上限 10 只标的
	fuyaoRecentCalendarDays  = 45 // 拉取近 20 个交易日所需的自然日回溯窗口
)

// SetFuyaoAPIKey 配置同花顺扶摇官方 API Key（仅存于内存，严禁写入日志）；传入空字符串表示仅用免费源。
func (c *Client) SetFuyaoAPIKey(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.fuyaoAPIKey = strings.TrimSpace(key)
	c.fuyaoDailyLimitedDate = ""
	c.mu.Unlock()
}

// HasFuyao 判断扶摇是否可用，冷却或日额度用尽时直接选择备源。
func (c *Client) HasFuyao() bool {
	if c == nil {
		return false
	}
	now := ShanghaiNow()
	if breaker := c.breakers["fuyao"]; breaker != nil && now.Before(breaker.OpenUntil()) {
		return false
	}
	today := now.Format(time.DateOnly)
	c.mu.Lock()
	active := c.fuyaoAPIKey != "" && c.fuyaoDailyLimitedDate != today
	c.mu.Unlock()
	return active
}

// FuyaoTHSCode 将 6 位 A 股代码转换为同花顺标准 thscode（如 600519.SH / 300059.SZ / 920001.BJ）。
func FuyaoTHSCode(code, market string) string {
	code = ExtractCode(code)
	if code == "" {
		return ""
	}
	if market == "" {
		market = MarketPrefix(code)
	}
	return code + "." + strings.ToUpper(market)
}

type fuyaoEnvelope struct {
	Code      int             `json:"code"`
	Message   string          `json:"message"`
	RequestID string          `json:"request_id"`
	Data      json.RawMessage `json:"data"`
}

// fuyaoGet 通过扶摇专属平滑并发池发起 GET 请求，校验响应信封与限流状态，并记录耗时指标。
func (c *Client) fuyaoGet(ctx context.Context, endpointTag, target, pathWithQuery string) (json.RawMessage, error) {
	if !c.HasFuyao() {
		return nil, errors.New("未启用扶摇数据源或今日额度已熔断")
	}
	if c.fuyaoPool != nil {
		if err := c.fuyaoPool.Acquire(ctx); err != nil {
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: "fuyao",
				Endpoint: endpointTag,
				Target:   target,
				Err:      err,
			})
			return nil, err
		}
		defer c.fuyaoPool.Release()
	}

	c.mu.Lock()
	apiKey := c.fuyaoAPIKey
	c.mu.Unlock()

	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fuyaoBaseURL+pathWithQuery, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-api-key", apiKey)
	req.Header.Set("Accept", "application/json")

	finish, err := c.breakers["fuyao"].Begin(time.Now())
	if err != nil {
		return nil, err
	}
	var breakerErr error
	defer func() { finish(utils.ClassifyDependencyFailure(breakerErr)) }()

	res, err := c.httpClient.Do(req)
	if err != nil {
		breakerErr = err
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: endpointTag,
			Target:   target,
			Duration: time.Since(started),
			Err:      err,
		})
		return nil, err
	}
	defer res.Body.Close()

	body, readErr := io.ReadAll(io.LimitReader(res.Body, maxMarketResponseBytes))
	if readErr != nil {
		breakerErr = readErr
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Duration:   time.Since(started),
			Err:        readErr,
		})
		return nil, readErr
	}

	var env fuyaoEnvelope
	unmarshalErr := json.Unmarshal(body, &env)
	if res.StatusCode == http.StatusTooManyRequests || env.Code == 4001 {
		status := utils.StatusError(res)
		status.Status = http.StatusTooManyRequests
		breakerErr = status
		msg := strings.TrimSpace(env.Message)
		if strings.Contains(strings.ToLower(msg), "daily_limited") {
			today := ShanghaiNow().Format("2006-01-02")
			c.mu.Lock()
			c.fuyaoDailyLimitedDate = today
			c.mu.Unlock()
			slog.Warn("同花顺扶摇触发今日额度上限，今日剩余请求自动切回东财/腾讯备源", "req_id", utils.RequestID(ctx))
		}
		limitErr := fmt.Errorf("扶摇限流(HTTP %d code=%d msg=%s)", res.StatusCode, env.Code, msg)
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        limitErr,
		})
		return nil, limitErr
	}

	if res.StatusCode != http.StatusOK {
		statusErr := utils.StatusError(res)
		breakerErr = statusErr
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        statusErr,
		})
		return nil, statusErr
	}
	if unmarshalErr != nil {
		breakerErr = unmarshalErr
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        unmarshalErr,
		})
		return nil, unmarshalErr
	}
	if env.Code != 0 {
		bizErr := fmt.Errorf("扶摇业务错误(code=%d msg=%s)", env.Code, env.Message)
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   "fuyao",
			Endpoint:   endpointTag,
			Target:     target,
			StatusCode: res.StatusCode,
			Bytes:      len(body),
			Duration:   time.Since(started),
			Err:        bizErr,
		})
		return nil, bizErr
	}

	c.metrics.Observe(ctx, utils.CallObservation{
		Provider:   "fuyao",
		Endpoint:   endpointTag,
		Target:     target,
		StatusCode: res.StatusCode,
		Bytes:      len(body),
		Duration:   time.Since(started),
	})
	return env.Data, nil
}

// fuyaoSearchStock 调用同花顺官方标的检索接口，按代码或中文简称解析 A 股标的。
func (c *Client) fuyaoSearchStock(ctx context.Context, keyword string) ([]StockInfo, error) {
	path := "/api/meta/tickers/search?asset_type=a-share&limit=8&q=" + url.QueryEscape(keyword)
	raw, err := c.fuyaoGet(ctx, "ticker_search", keyword, path)
	if err != nil {
		return nil, err
	}
	var data struct {
		Item []struct {
			Ticker   string `json:"ticker"`
			Name     string `json:"name"`
			Exchange string `json:"exchange"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	out := make([]StockInfo, 0, len(data.Item))
	for _, it := range data.Item {
		code := ExtractCode(it.Ticker)
		if code == "" {
			continue
		}
		mkt := strings.ToLower(strings.TrimSpace(it.Exchange))
		if mkt != "sh" && mkt != "sz" && mkt != "bj" {
			mkt = MarketPrefix(code)
		}
		out = append(out, StockInfo{
			Code:   code,
			Market: mkt,
			Name:   strings.TrimSpace(it.Name),
		})
	}
	return out, nil
}

// fuyaoFetchIndices 调用同花顺官方指数快照接口获取四大宽基指数及权威最新交易日期。
func (c *Client) fuyaoFetchIndices(ctx context.Context) ([]IndexQuote, string, error) {
	path := "/api/a-share-index/prices/snapshot?thscodes=000001.SH,399001.SZ,399006.SZ,000688.SH"
	raw, err := c.fuyaoGet(ctx, "index_snapshot", "4_indices", path)
	if err != nil {
		return nil, "", err
	}
	var data struct {
		Timestamp int64 `json:"timestamp"`
		Item      []struct {
			THSCode            string  `json:"thscode"`
			Ticker             string  `json:"ticker"`
			LastPrice          float64 `json:"last_price"`
			PriceChangeRatioPc float64 `json:"price_change_ratio_pct"`
			Turnover           float64 `json:"turnover"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &data); err != nil || len(data.Item) == 0 {
		return nil, "", errors.New("扶摇指数快照为空")
	}
	nameMap := map[string]string{
		"000001": "上证指数",
		"399001": "深证成指",
		"399006": "创业板指",
		"000688": "科创50",
	}
	order := []string{"000001", "399001", "399006", "000688"}
	parsed := map[string]IndexQuote{}
	for _, it := range data.Item {
		// 同花顺指数的 ticker 可能是内部码（如上证指数为 1A0001），优先按标准 thscode 前缀提取 6 位代码。
		code := ""
		if prefix, _, ok := strings.Cut(strings.TrimSpace(it.THSCode), "."); ok {
			code = prefix
		}
		if _, ok := nameMap[code]; !ok {
			code = strings.TrimSpace(it.Ticker)
		}
		name, ok := nameMap[code]
		if !ok || it.LastPrice <= 0 {
			continue
		}
		parsed[code] = IndexQuote{
			Code:     code,
			Name:     name,
			Price:    round2(it.LastPrice),
			PctChg:   round2(it.PriceChangeRatioPc),
			AmountYi: round2(it.Turnover / 1e8),
		}
	}
	indices := make([]IndexQuote, 0, len(order))
	for _, code := range order {
		if q, ok := parsed[code]; ok {
			indices = append(indices, q)
		}
	}
	if len(indices) == 0 {
		return nil, "", errors.New("扶摇指数数据无有效点位")
	}
	tradeDate := ""
	if data.Timestamp > 0 {
		tz := time.FixedZone("Asia/Shanghai", 8*3600)
		tradeDate = time.UnixMilli(data.Timestamp).In(tz).Format("2006-01-02")
	}
	return indices, tradeDate, nil
}

// fuyaoFetchBatchQuotes 调用同花顺官方批量行情快照接口（干净 UTF-8，无乱码），返回按 6 位代码索引的行情映射。
func (c *Client) fuyaoFetchBatchQuotes(ctx context.Context, codes []string) (map[string]PoolStock, error) {
	if len(codes) == 0 {
		return map[string]PoolStock{}, nil
	}
	thsCodes := make([]string, 0, len(codes))
	for _, code := range codes {
		if tc := FuyaoTHSCode(code, ""); tc != "" {
			thsCodes = append(thsCodes, tc)
		}
	}
	if len(thsCodes) == 0 {
		return map[string]PoolStock{}, nil
	}
	path := "/api/a-share/prices/snapshot?thscodes=" + url.QueryEscape(strings.Join(thsCodes, ","))
	raw, err := c.fuyaoGet(ctx, "prices_snapshot", fmt.Sprintf("batch=%d", len(thsCodes)), path)
	if err != nil {
		return nil, err
	}
	var data struct {
		Item []struct {
			Ticker             string  `json:"ticker"`
			LastPrice          float64 `json:"last_price"`
			PriceChangeRatioPc float64 `json:"price_change_ratio_pct"`
			OpenPrice          float64 `json:"open_price"`
			HighPrice          float64 `json:"high_price"`
			LowPrice           float64 `json:"low_price"`
			PrevPrice          float64 `json:"prev_price"`
			Turnover           float64 `json:"turnover"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	out := make(map[string]PoolStock, len(data.Item))
	for _, it := range data.Item {
		code := ExtractCode(it.Ticker)
		if code == "" || it.LastPrice <= 0 {
			continue
		}
		openPct := 0.0
		if it.PrevPrice > 0 && it.OpenPrice > 0 {
			openPct = round2((it.OpenPrice - it.PrevPrice) / it.PrevPrice * 100)
		}
		out[code] = PoolStock{
			Code:      code,
			Market:    MarketPrefix(code),
			Price:     round2(it.LastPrice),
			PrevClose: round2(it.PrevPrice),
			Open:      round2(it.OpenPrice),
			High:      round2(it.HighPrice),
			Low:       round2(it.LowPrice),
			PctChg:    round2(it.PriceChangeRatioPc),
			OpenPct:   openPct,
			AmountYi:  round2(it.Turnover / 1e8),
		}
	}
	return out, nil
}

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

// FetchFuyaoHotStocks 并发拉取同花顺官方 A 股热股榜与小时飙升榜（带 30 秒短缓存），显著增强短线高辨识度召回。
func (c *Client) FetchFuyaoHotStocks(ctx context.Context, limit int) ([]PoolStock, error) {
	if !c.HasFuyao() {
		return nil, nil
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.hotStockCache != nil && now.Before(c.hotStockCache.expiresAt) {
		out := slices.Clone(c.hotStockCache.items)
		c.mu.Unlock()
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "hot_stock_list",
			Target:   "cache",
			Cached:   true,
		})
		return out, nil
	}
	c.mu.Unlock()
	if limit <= 0 || limit > 50 {
		limit = 25
	}
	type hotReq struct {
		tag  string
		path string
	}
	reqs := []hotReq{
		{tag: "hot_stock_list", path: fmt.Sprintf("/api/a-share/special-data/hot-stock-list?period=day&limit=%d", limit)},
		{tag: "skyrocket_list", path: fmt.Sprintf("/api/a-share/special-data/skyrocket-list?period=hour&limit=%d", min(limit, 20))},
	}
	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_hot_lists", Workers: 2, Quiet: true},
		reqs,
		func(r hotReq, _ int) string { return r.tag },
		func(taskCtx context.Context, r hotReq) (json.RawMessage, error) {
			return c.fuyaoGet(taskCtx, r.tag, fmt.Sprintf("top=%d", limit), r.path)
		},
	)

	nameByCode := map[string]string{}
	sourceByCode := map[string][]string{}
	var codes []string
	for i, res := range results {
		if res.Err != nil {
			continue
		}
		var data struct {
			Item []struct {
				Ticker string `json:"ticker"`
				Name   string `json:"name"`
			} `json:"item"`
		}
		if json.Unmarshal(res.Value, &data) != nil {
			continue
		}
		srcTag := reqs[i].tag
		for _, it := range data.Item {
			code := ExtractCode(it.Ticker)
			if code == "" {
				continue
			}
			if _, ok := nameByCode[code]; !ok {
				nameByCode[code] = strings.TrimSpace(it.Name)
				codes = append(codes, code)
			}
			sourceByCode[code] = append(sourceByCode[code], srcTag)
		}
	}
	if len(codes) == 0 {
		return nil, nil
	}

	quotes, err := c.fuyaoFetchBatchQuotes(ctx, codes)
	if err != nil {
		return nil, err
	}
	out := make([]PoolStock, 0, len(codes))
	for _, code := range codes {
		st, ok := quotes[code]
		if !ok {
			continue
		}
		st.Name = nameByCode[code]
		st.Sources = append(sourceByCode[code], "fuyao_hot")
		out = append(out, st)
	}
	ttl := 30 * time.Second
	if SessionState(now) == "盘后收盘" {
		ttl = 5 * time.Minute
	}
	c.mu.Lock()
	c.hotStockCache = &cachedPoolStocks{items: slices.Clone(out), expiresAt: now.Add(ttl)}
	c.mu.Unlock()
	return out, nil
}

// FetchDailyBarsBatchFuyao 使用扶摇原生 historical-batch 接口每批 10 只并行拉取近 20 日前复权 K 线并回写本地 SQLite 缓存。
func (c *Client) FetchDailyBarsBatchFuyao(ctx context.Context, stocks []StockInfo, store RegistryStore, todayStr string, isClosed bool) map[string][]DailyBar {
	if !c.HasFuyao() || len(stocks) == 0 {
		return nil
	}
	now := ShanghaiNow()
	endMS := now.UnixMilli()
	startMS := now.AddDate(0, 0, -fuyaoRecentCalendarDays).UnixMilli()

	chunks := make([][]StockInfo, 0, (len(stocks)+fuyaoHistoricalBatchSize-1)/fuyaoHistoricalBatchSize)
	for i := 0; i < len(stocks); i += fuyaoHistoricalBatchSize {
		chunks = append(chunks, stocks[i:min(i+fuyaoHistoricalBatchSize, len(stocks))])
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_daily_bars_batch", Workers: min(4, len(chunks)), Quiet: true},
		chunks,
		func(chunk []StockInfo, idx int) string { return fmt.Sprintf("kline_batch_%d(%d)", idx, len(chunk)) },
		func(taskCtx context.Context, chunk []StockInfo) (map[string][]DailyBar, error) {
			thsList := make([]string, 0, len(chunk))
			for _, st := range chunk {
				if tc := FuyaoTHSCode(st.Code, st.Market); tc != "" {
					thsList = append(thsList, tc)
				}
			}
			path := fmt.Sprintf("/api/a-share/prices/historical-batch?thscodes=%s&interval=1d&start=%d&end=%d&adjust=forward",
				url.QueryEscape(strings.Join(thsList, ",")), startMS, endMS)
			raw, err := c.fuyaoGet(taskCtx, "historical_batch", fmt.Sprintf("batch=%d", len(thsList)), path)
			if err != nil {
				return nil, err
			}
			var data struct {
				Item []struct {
					THSCode string `json:"thscode"`
					Bars    []struct {
						DateMS   int64   `json:"date_ms"`
						Open     float64 `json:"open_price"`
						High     float64 `json:"high_price"`
						Low      float64 `json:"low_price"`
						Close    float64 `json:"close_price"`
						Volume   float64 `json:"volume"`
						Turnover float64 `json:"turnover"`
					} `json:"item"`
				} `json:"item"`
			}
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil, err
			}
			tz := time.FixedZone("Asia/Shanghai", 8*3600)
			batchOut := make(map[string][]DailyBar, len(data.Item))
			for _, grp := range data.Item {
				code := ExtractCode(grp.THSCode)
				if code == "" || len(grp.Bars) == 0 {
					continue
				}
				bars := make([]DailyBar, 0, len(grp.Bars))
				var prevClose float64
				for _, b := range grp.Bars {
					d := time.UnixMilli(b.DateMS).In(tz).Format("2006-01-02")
					pct := 0.0
					if prevClose > 0 {
						pct = round2((b.Close - prevClose) / prevClose * 100)
					}
					prevClose = b.Close
					bars = append(bars, DailyBar{
						TradeDate: d,
						Open:      round2(b.Open),
						Close:     round2(b.Close),
						High:      round2(b.High),
						Low:       round2(b.Low),
						Volume:    b.Volume / 100, // 股转为手，与原有日 K 缓存单位保持一致
						Amount:    b.Turnover,
						PctChg:    pct,
					})
				}
				if len(bars) > defaultRecentBarDays {
					bars = bars[len(bars)-defaultRecentBarDays:]
				}
				batchOut[code] = bars
				if store != nil {
					var toSave []DailyBar
					for _, bar := range bars {
						if bar.TradeDate < todayStr || isClosed {
							toSave = append(toSave, bar)
						}
					}
					if len(toSave) > 0 {
						_ = store.SaveDailyBars(taskCtx, code, toSave)
					}
				}
			}
			return batchOut, nil
		},
	)

	merged := make(map[string][]DailyBar, len(stocks))
	for _, r := range results {
		if r.Err != nil {
			continue
		}
		for code, bars := range r.Value {
			merged[code] = bars
		}
	}
	return merged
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
		TradeDate  string `json:"trade_date"`
		StockItems []struct {
			Ticker      string  `json:"ticker"`
			Name        string  `json:"name"`
			Change      float64 `json:"change"`
			Amount      float64 `json:"amount"`
			NetValue    float64 `json:"net_value"`
			BuyValue    float64 `json:"buy_value"`
			LimitReason string  `json:"limit_reason"`
			RangeDays   int     `json:"range_days"`
		} `json:"stock_items"`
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

// FetchFuyaoHotIndustries 基于同花顺官方行业指数目录（12h 缓存）与批量指数快照计算当日领涨主线行业榜。
func (c *Client) FetchFuyaoHotIndustries(ctx context.Context, limit int) ([]HotSector, error) {
	if !c.HasFuyao() {
		return nil, errors.New("未启用扶摇数据源")
	}
	if limit <= 0 {
		limit = 10
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.hotIndCache != nil && now.Before(c.hotIndCache.expiresAt) {
		cached := slices.Clone(c.hotIndCache.items)
		c.mu.Unlock()
		if len(cached) > limit {
			cached = cached[:limit]
		}
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "industry_snapshot",
			Target:   "cache",
			Cached:   true,
		})
		return cached, nil
	}
	var catalog []thsIndexItem
	if c.thsIndustryCache != nil && now.Before(c.thsIndustryCache.expiresAt) {
		catalog = slices.Clone(c.thsIndustryCache.items)
	}
	c.mu.Unlock()

	if len(catalog) == 0 {
		raw, err := c.fuyaoGet(ctx, "ths_index_list", "industry", "/api/a-share-index/catalog/ths-index-list?tag=industry")
		if err != nil {
			return nil, err
		}
		var data struct {
			Item []thsIndexItem `json:"item"`
		}
		if err := json.Unmarshal(raw, &data); err != nil || len(data.Item) == 0 {
			return nil, errors.New("扶摇行业指数目录为空")
		}
		catalog = data.Item
		c.mu.Lock()
		c.thsIndustryCache = &cachedTHSIndustries{items: slices.Clone(catalog), expiresAt: now.Add(12 * time.Hour)}
		c.mu.Unlock()
	}

	nameByCode := make(map[string]string, len(catalog))
	// 优先仅拉取 881xxx.TI 主力行业指数（约 76 个，与 ths-index-list-by-stock 个股行业口径 100% 一致，仅需 2 次快照请求）。
	var filtered []thsIndexItem
	for _, it := range catalog {
		if strings.HasPrefix(it.THSCode, "881") && !isNoiseSectorName(it.Name) {
			filtered = append(filtered, it)
		}
	}
	if len(filtered) == 0 {
		filtered = catalog
	}
	chunks := make([][]string, 0, (len(filtered)+59)/60)
	for i := 0; i < len(filtered); i += 60 {
		end := min(i+60, len(filtered))
		chunk := make([]string, 0, end-i)
		for _, it := range filtered[i:end] {
			if it.THSCode == "" || isNoiseSectorName(it.Name) {
				continue
			}
			nameByCode[it.THSCode] = strings.TrimSpace(it.Name)
			chunk = append(chunk, it.THSCode)
		}
		if len(chunk) > 0 {
			chunks = append(chunks, chunk)
		}
	}

	res, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_industry_snapshots", Workers: min(3, len(chunks)), Quiet: true},
		chunks,
		func(ch []string, idx int) string { return fmt.Sprintf("ind_%d(%d)", idx, len(ch)) },
		func(taskCtx context.Context, ch []string) ([]HotSector, error) {
			path := "/api/a-share-index/prices/snapshot?thscodes=" + url.QueryEscape(strings.Join(ch, ","))
			raw, err := c.fuyaoGet(taskCtx, "industry_snapshot", fmt.Sprintf("batch=%d", len(ch)), path)
			if err != nil {
				return nil, err
			}
			var data struct {
				Item []struct {
					THSCode  string  `json:"thscode"`
					PctChg   float64 `json:"price_change_ratio_pct"`
					Turnover float64 `json:"turnover"`
				} `json:"item"`
			}
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil, err
			}
			out := make([]HotSector, 0, len(data.Item))
			for _, it := range data.Item {
				name := nameByCode[it.THSCode]
				if name == "" {
					continue
				}
				out = append(out, HotSector{
					Code:   it.THSCode,
					Name:   name,
					Kind:   "industry",
					PctChg: round2(it.PctChg),
				})
			}
			return out, nil
		},
	)

	var all []HotSector
	for _, r := range res {
		if r.Err == nil {
			all = append(all, r.Value...)
		}
	}
	if len(all) == 0 {
		return nil, errors.New("扶摇行业指数快照为空")
	}
	slices.SortFunc(all, func(a, b HotSector) int {
		if a.PctChg != b.PctChg {
			if a.PctChg > b.PctChg {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	indTTL := 30 * time.Second
	if SessionState(now) == "盘后收盘" {
		indTTL = 5 * time.Minute
	}
	c.mu.Lock()
	c.hotIndCache = &cachedHotSectors{items: slices.Clone(all), expiresAt: now.Add(indTTL)}
	c.mu.Unlock()
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// FetchFuyaoStockIndustries 批量反查个股所属同花顺行业名（静态属性进程内缓存复用，仅对新出现标的请求接口）。
func (c *Client) FetchFuyaoStockIndustries(ctx context.Context, codes []string) (map[string]string, error) {
	if !c.HasFuyao() || len(codes) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(codes))
	seen := map[string]bool{}
	thsList := make([]string, 0, min(len(codes), 100))

	c.mu.Lock()
	for _, raw := range codes {
		code := ExtractCode(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		if c.stockIndMap != nil {
			if ind, ok := c.stockIndMap[code]; ok && ind != "" {
				out[code] = ind
				continue
			}
		}
		if len(thsList) < 100 {
			thsList = append(thsList, FuyaoTHSCode(code, ""))
		}
	}
	c.mu.Unlock()

	if len(thsList) == 0 {
		return out, nil
	}
	path := "/api/a-share-index/constituents/ths-index-list-by-stock?type=industry&thscode=" + url.QueryEscape(strings.Join(thsList, ","))
	raw, err := c.fuyaoGet(ctx, "stock_industries", fmt.Sprintf("batch=%d", len(thsList)), path)
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
	var data struct {
		Item []struct {
			THSCode   string `json:"thscode"`
			IndexList []struct {
				Name string `json:"name"`
			} `json:"index_list"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return out, err
	}
	c.mu.Lock()
	if c.stockIndMap == nil {
		c.stockIndMap = map[string]string{}
	}
	for _, grp := range data.Item {
		code := ExtractCode(grp.THSCode)
		if code == "" || len(grp.IndexList) == 0 {
			continue
		}
		if name := strings.TrimSpace(grp.IndexList[0].Name); name != "" {
			out[code] = name
			c.stockIndMap[code] = name
		}
	}
	c.mu.Unlock()
	return out, nil
}

// fuyaoFetchNews 并发拉取同花顺官方个股公告与分时新闻资讯。
func (c *Client) fuyaoFetchNews(ctx context.Context, stock StockInfo) ([]NewsItem, error) {
	ths := FuyaoTHSCode(stock.Code, stock.Market)
	if ths == "" {
		return nil, errors.New("无效股票代码")
	}
	type newsReq struct {
		tag  string
		path string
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
				Title string `json:"title"`
				Date  string `json:"date"`
			} `json:"items"`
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
				Title         string `json:"title"`
				PublishTimeMS int64  `json:"publish_time_ms"`
			} `json:"items"`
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

// FetchFuyaoAnomalies 批量查询指定股票当日异动原因（单次最多 50 只，带 45 秒按股缓存以节省高频刷新配额）。
func (c *Client) FetchFuyaoAnomalies(ctx context.Context, codes []string) (map[string]StockAnomaly, error) {
	if !c.HasFuyao() || len(codes) == 0 {
		return nil, nil
	}
	now := ShanghaiNow()
	out := make(map[string]StockAnomaly, len(codes))
	seen := make(map[string]bool, len(codes))
	thsList := make([]string, 0, min(50, len(codes)))

	c.mu.Lock()
	for _, raw := range codes {
		code := ExtractCode(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		if c.anomalyCache != nil {
			if cached, ok := c.anomalyCache[code]; ok && now.Before(cached.expiresAt) {
				if cached.item.Content != "" {
					out[code] = cached.item
				}
				continue
			}
		}
		if len(thsList) < 50 {
			thsList = append(thsList, FuyaoTHSCode(code, MarketPrefix(code)))
		}
	}
	c.mu.Unlock()

	if len(thsList) == 0 {
		return out, nil
	}
	path := "/api/a-share/special-data/anomaly-analysis-stock?thscodes=" + url.QueryEscape(strings.Join(thsList, ","))
	raw, err := c.fuyaoGet(ctx, "anomaly_analysis_stock", fmt.Sprintf("batch=%d", len(thsList)), path)
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
	var data struct {
		Item []struct {
			THSCode         string   `json:"thscode"`
			TagName         string   `json:"tag_name"`
			AnalysisContent string   `json:"analysis_content"`
			KeywordList     []string `json:"keyword_list"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return out, err
	}
	ttl := 45 * time.Second
	if SessionState(now) == "盘后收盘" {
		ttl = 10 * time.Minute
	}
	queriedCodes := make(map[string]bool, len(thsList))
	for _, ths := range thsList {
		queriedCodes[ExtractCode(ths)] = true
	}
	c.mu.Lock()
	if c.anomalyCache == nil {
		c.anomalyCache = map[string]cachedAnomaly{}
	}
	for _, it := range data.Item {
		code := ExtractCode(it.THSCode)
		content := strings.TrimSpace(it.AnalysisContent)
		if code == "" || content == "" {
			continue
		}
		item := StockAnomaly{
			Code:     code,
			TagName:  strings.TrimSpace(it.TagName),
			Content:  content,
			Keywords: it.KeywordList,
		}
		out[code] = item
		c.anomalyCache[code] = cachedAnomaly{item: item, expiresAt: now.Add(ttl)}
		delete(queriedCodes, code)
	}
	// 当日暂无异动的股票也写入短负缓存，避免 5s/10s 自刷时反复空查。
	for code := range queriedCodes {
		c.anomalyCache[code] = cachedAnomaly{expiresAt: now.Add(ttl)}
	}
	c.mu.Unlock()
	return out, nil
}

// FetchFuyaoLimitUpLadder 获取近 30 日连板天梯矩阵，提取最新交易日连板梯队与近期最高板脉络，带短周期内存缓存。
func (c *Client) FetchFuyaoLimitUpLadder(ctx context.Context) (*LimitUpLadder, error) {
	if !c.HasFuyao() {
		return nil, nil
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.ladderCache != nil && now.Before(c.ladderCache.expiresAt) {
		cp := *c.ladderCache.ladder
		c.mu.Unlock()
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "limit_up_ladder",
			Target:   "cache",
			Cached:   true,
		})
		return &cp, nil
	}
	c.mu.Unlock()

	raw, err := c.fuyaoGet(ctx, "limit_up_ladder", "30d", "/api/a-share/special-data/limit-up-ladder")
	if err != nil {
		return nil, err
	}
	type rawLadderItem struct {
		THSCode     string `json:"thscode"`
		Ticker      string `json:"ticker"`
		Name        string `json:"name"`
		BoardNum    int    `json:"board_num"`
		SealNextDay *bool  `json:"seal_nextday"`
	}
	type rawBoards struct {
		TwoBoard   []rawLadderItem `json:"two_board"`
		ThreeBoard []rawLadderItem `json:"three_board"`
		FourBoard  []rawLadderItem `json:"four_board"`
		FiveBoard  []rawLadderItem `json:"five_board"`
		SixBoard   []rawLadderItem `json:"six_board"`
		SevenOver  []rawLadderItem `json:"seven_over"`
	}
	var data struct {
		Item []struct {
			Date   string    `json:"date"`
			Boards rawBoards `json:"boards"`
		} `json:"item"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if len(data.Item) == 0 {
		return nil, nil
	}

	// 按日期倒序确保第 0 条是最新交易日。
	slices.SortFunc(data.Item, func(a, b struct {
		Date   string    `json:"date"`
		Boards rawBoards `json:"boards"`
	}) int {
		return strings.Compare(b.Date, a.Date)
	})

	convertStocks := func(list []rawLadderItem, fallbackBoard int) []LadderStock {
		out := make([]LadderStock, 0, len(list))
		for _, it := range list {
			code := ExtractCode(it.Ticker)
			if code == "" {
				code = ExtractCode(it.THSCode)
			}
			name := strings.TrimSpace(it.Name)
			if code == "" || name == "" {
				continue
			}
			bn := it.BoardNum
			if bn <= 0 {
				bn = fallbackBoard
			}
			out = append(out, LadderStock{
				Code:        code,
				Name:        name,
				BoardNum:    bn,
				SealNextDay: it.SealNextDay,
			})
		}
		return out
	}

	latest := data.Item[0]
	specs := []struct {
		boardNum int
		label    string
		items    []rawLadderItem
	}{
		{7, "7板+", latest.Boards.SevenOver},
		{6, "6板", latest.Boards.SixBoard},
		{5, "5板", latest.Boards.FiveBoard},
		{4, "4板", latest.Boards.FourBoard},
		{3, "3板", latest.Boards.ThreeBoard},
		{2, "2板", latest.Boards.TwoBoard},
	}

	ladder := &LimitUpLadder{
		TradeDate: formatCompactDate(latest.Date),
		Tiers:     make([]LadderTier, 0),
	}
	for _, sp := range specs {
		stocks := convertStocks(sp.items, sp.boardNum)
		if len(stocks) == 0 {
			continue
		}
		tierMax := sp.boardNum
		for _, st := range stocks {
			if st.BoardNum > tierMax {
				tierMax = st.BoardNum
			}
		}
		if tierMax > ladder.MaxBoard {
			ladder.MaxBoard = tierMax
		}
		label := sp.label
		if sp.boardNum == 7 && tierMax > 7 {
			label = fmt.Sprintf("%d板", tierMax)
		}
		ladder.Tiers = append(ladder.Tiers, LadderTier{
			BoardNum: sp.boardNum,
			Label:    label,
			Count:    len(stocks),
			Stocks:   stocks,
		})
	}

	// 提取近 10 个交易日的最高板高度走势（按时间正序，方便前端从左到右展示）。
	histLimit := min(10, len(data.Item))
	recent := make([]LadderHeightPoint, 0, histLimit)
	for i := histLimit - 1; i >= 0; i-- {
		day := data.Item[i]
		allGroups := [][]rawLadderItem{
			day.Boards.SevenOver,
			day.Boards.SixBoard,
			day.Boards.FiveBoard,
			day.Boards.FourBoard,
			day.Boards.ThreeBoard,
			day.Boards.TwoBoard,
		}
		dayMax := 0
		highCnt := 0
		for gi, grp := range allGroups {
			highCnt += len(grp)
			fallback := 7 - gi
			for _, it := range grp {
				bn := it.BoardNum
				if bn <= 0 {
					bn = fallback
				}
				if bn > dayMax {
					dayMax = bn
				}
			}
		}
		recent = append(recent, LadderHeightPoint{
			Date:      formatCompactDate(day.Date),
			MaxBoard:  dayMax,
			HighCount: highCnt,
		})
	}
	ladder.RecentHeight = recent

	ttl := 90 * time.Second
	if SessionState(now) == "盘后收盘" {
		ttl = 15 * time.Minute
	}
	c.mu.Lock()
	c.ladderCache = &cachedLimitUpLadder{ladder: ladder, expiresAt: now.Add(ttl)}
	c.mu.Unlock()
	cp := *ladder
	return &cp, nil
}

// FetchFuyaoAbnormalMonitors 查询交易所当前处于「严重异动」或「重点监控」区间的股票列表（6 小时内存缓存）。
func (c *Client) FetchFuyaoAbnormalMonitors(ctx context.Context) (map[string]AbnormalMonitorItem, error) {
	if !c.HasFuyao() {
		return nil, nil
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.monitorCache != nil && now.Before(c.monitorCache.expiresAt) {
		out := make(map[string]AbnormalMonitorItem, len(c.monitorCache.byCode))
		for k, v := range c.monitorCache.byCode {
			out[k] = v
		}
		c.mu.Unlock()
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "abnormal_monitor",
			Target:   "cache",
			Cached:   true,
		})
		return out, nil
	}
	c.mu.Unlock()

	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	byCode := map[string]AbnormalMonitorItem{}
	for page := 1; page <= 3; page++ {
		path := fmt.Sprintf("/api/a-share/special-data/abnormal-monitor-list?state=current&page=%d&size=30", page)
		raw, err := c.fuyaoGet(ctx, "abnormal_monitor", fmt.Sprintf("page=%d", page), path)
		if err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}
		var data struct {
			Item []struct {
				THSCode      *string `json:"thscode"`
				Name         *string `json:"name"`
				StartDateMS  int64   `json:"start_date_ms"`
				EndDateMS    *int64  `json:"end_date_ms"`
				MonitorType  int     `json:"monitor_type"`
				MonitorLabel string  `json:"monitor_label"`
			} `json:"item"`
			Pagination struct {
				HasNext bool `json:"has_next"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			if page == 1 {
				return nil, err
			}
			break
		}
		for _, it := range data.Item {
			if it.THSCode == nil {
				continue
			}
			code := ExtractCode(*it.THSCode)
			if code == "" {
				continue
			}
			name := ""
			if it.Name != nil {
				name = strings.TrimSpace(*it.Name)
			}
			label := strings.TrimSpace(it.MonitorLabel)
			if label == "" {
				if it.MonitorType == 1 || it.MonitorType == 2 {
					label = "严重异动"
				} else {
					label = "重点监控"
				}
			}
			startDate := ""
			if it.StartDateMS > 0 {
				startDate = time.UnixMilli(it.StartDateMS).In(tz).Format("2006-01-02")
			}
			endDate := ""
			if it.EndDateMS != nil && *it.EndDateMS > 0 {
				endDate = time.UnixMilli(*it.EndDateMS).In(tz).Format("2006-01-02")
			}
			byCode[code] = AbnormalMonitorItem{
				Code:        code,
				Name:        name,
				MonitorType: it.MonitorType,
				Label:       label,
				StartDate:   startDate,
				EndDate:     endDate,
			}
		}
		if !data.Pagination.HasNext {
			break
		}
	}

	c.mu.Lock()
	c.monitorCache = &cachedAbnormalMonitors{
		byCode:    byCode,
		expiresAt: now.Add(6 * time.Hour),
	}
	c.mu.Unlock()
	out := make(map[string]AbnormalMonitorItem, len(byCode))
	for k, v := range byCode {
		out[k] = v
	}
	return out, nil
}

func formatCompactDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) == 8 && !strings.Contains(raw, "-") {
		return raw[:4] + "-" + raw[4:6] + "-" + raw[6:8]
	}
	return raw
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

// FetchPoolTradingDates 优先读取扶摇交易所日历，未配置时以指数日 K 日期作为备源。
func (c *Client) FetchPoolTradingDates(ctx context.Context) []string {
	if c.HasFuyao() {
		raw, err := c.fuyaoGet(ctx, "trading_days", "a_share", "/api/a-share/calendar/trading-days")
		if err == nil {
			var data struct {
				Items []struct {
					Date string `json:"date"`
				} `json:"item"`
			}
			if json.Unmarshal(raw, &data) == nil {
				var dates []string
				for _, item := range data.Items {
					if date := parseCompactDate(item.Date); date != "" {
						dates = append(dates, date)
					}
				}
				if len(dates) > 0 {
					return dates
				}
			}
		}
	}
	bars, err := c.fetchEMKlines(ctx, StockInfo{Code: "000001", Market: "sh"}, 120)
	if err != nil {
		return nil
	}
	dates := make([]string, 0, len(bars))
	for _, bar := range bars {
		dates = append(dates, bar.TradeDate)
	}
	return dates
}
