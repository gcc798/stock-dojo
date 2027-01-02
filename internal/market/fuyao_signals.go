package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/infra"
)

type cachedAnomaly struct {
	item      StockAnomaly // 该证券最近取得的异动说明
	expiresAt time.Time    // 异动说明缓存的截止时间
}

type cachedAbnormalMonitors struct {
	byCode    map[string]AbnormalMonitorItem // 按证券代码索引的异常监控状态
	expiresAt time.Time                      // 监控状态缓存的截止时间
}

type cachedLimitUpLadder struct {
	ladder    *LimitUpLadder // 最近一次有效的连板天梯
	expiresAt time.Time      // 连板天梯缓存的截止时间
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
		c.metrics.Observe(ctx, infra.CallObservation{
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
		tag  string // 热榜来源的观测指标名
		path string // 扶摇热榜端点路径及参数
	}
	reqs := []hotReq{
		{tag: "hot_stock_list", path: fmt.Sprintf("/api/a-share/special-data/hot-stock-list?period=day&limit=%d", limit)},
		{tag: "skyrocket_list", path: fmt.Sprintf("/api/a-share/special-data/skyrocket-list?period=hour&limit=%d", min(limit, 20))},
	}
	results, _ := infra.RunBatch(
		ctx,
		infra.BatchOptions{Name: "fuyao_hot_lists", Workers: 2, Quiet: true},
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
				Ticker string `json:"ticker"` // 供应商原始证券代码
				Name   string `json:"name"`   // 对象名称或证券简称
			} `json:"item"` // 当前端点返回的单项或数组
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
			THSCode         string   `json:"thscode"`          // 同花顺证券或指数标准代码
			TagName         string   `json:"tag_name"`         // 供应商给出的标签名称
			AnalysisContent string   `json:"analysis_content"` // 供应商附带的异动分析
			KeywordList     []string `json:"keyword_list"`     // 供应商返回的关键词列表
		} `json:"item"` // 当前端点返回的单项或数组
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
		c.metrics.Observe(ctx, infra.CallObservation{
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
		THSCode     string `json:"thscode"`      // 带交易所后缀的同花顺证券代码
		Ticker      string `json:"ticker"`       // 供应商原始证券代码
		Name        string `json:"name"`         // 证券简称
		BoardNum    int    `json:"board_num"`    // 该证券的连续涨停板数
		SealNextDay *bool  `json:"seal_nextday"` // 上游标注的次日封板信息
	}
	type rawBoards struct {
		TwoBoard   []rawLadderItem `json:"two_board"`   // 两板梯队
		ThreeBoard []rawLadderItem `json:"three_board"` // 三板梯队
		FourBoard  []rawLadderItem `json:"four_board"`  // 四板梯队
		FiveBoard  []rawLadderItem `json:"five_board"`  // 五板梯队
		SixBoard   []rawLadderItem `json:"six_board"`   // 六板梯队
		SevenOver  []rawLadderItem `json:"seven_over"`  // 七板及以上梯队
	}
	var data struct {
		Item []struct {
			Date   string    `json:"date"`   // 该条记录所属的日期或发布时间
			Boards rawBoards `json:"boards"` // 标的已连续涨停的交易日数
		} `json:"item"` // 当前端点返回的单项或数组
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if len(data.Item) == 0 {
		return nil, nil
	}

	// 按日期倒序确保第 0 条是最新交易日。
	slices.SortFunc(data.Item, func(a, b struct {
		Date   string    `json:"date"`   // 该条记录所属的日期或发布时间
		Boards rawBoards `json:"boards"` // 标的已连续涨停的交易日数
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
		boardNum int             // 连板计数对应的梯队
		label    string          // 用于展示或追踪的读者可见说明
		items    []rawLadderItem // 该分组包含的结果条目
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
		c.metrics.Observe(ctx, infra.CallObservation{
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
				THSCode      *string `json:"thscode"`       // 同花顺证券或指数标准代码
				Name         *string `json:"name"`          // 对象名称或证券简称
				StartDateMS  int64   `json:"start_date_ms"` // 监管或监控区间起点，单位毫秒
				EndDateMS    *int64  `json:"end_date_ms"`   // 监管或监控区间终点，单位毫秒
				MonitorType  int     `json:"monitor_type"`  // 供应商定义的监控类型
				MonitorLabel string  `json:"monitor_label"` // 供应商返回的监控提示文字
			} `json:"item"` // 当前端点返回的单项或数组
			Pagination struct {
				HasNext bool `json:"has_next"` // 当前接口是否还有后续页
			} `json:"pagination"` // 供应商公布的分页状态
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
