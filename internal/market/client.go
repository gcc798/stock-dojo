package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 行情客户端超时、缓存周期与拉取条数常量。
const (
	marketHTTPTimeout      = 6 * time.Second  // 单次外部行情 HTTP 请求超时上限
	maxMarketResponseBytes = 2 << 20          // 单次行情响应体最大读取字节数（2 MiB）
	intradaySnapshotTTL    = 45 * time.Second // 盘中或午休阶段的个股快照内存缓存时长
	closedSnapshotTTL      = 8 * time.Minute  // 盘后收盘阶段的个股快照内存缓存时长
	defaultRecentBarDays   = 20               // 默认拉取并展示的近期日 K 线交易日数
	minCachedBarThreshold  = 15               // 本地已缓存日 K 达到该天数后改为增量拉取
	incrementalBarDays     = 5                // 增量拉取最近交易日的 K 线天数
	maxStoredConcepts      = 6                // 回写本地码表时最多保留的核心概念数量
)

// Client 聚合免费公开 A 股接口（东方财富为主源、腾讯为备源），并提供短周期内存缓存。
type Client struct {
	httpClient *http.Client              // 带超时控制的行情 HTTP 客户端
	mu         sync.Mutex                // 保护内存缓存读写的互斥锁
	snapCache  map[string]cachedSnapshot // 个股多维快照短周期缓存（键为 代码:时段）
	breadCache map[string]cachedBreadth  // 全市场涨停情绪池短周期缓存（键为 YYYYMMDD）
}

type cachedSnapshot struct {
	snap      *StockSnapshot // 已缓存的个股盘面快照
	expiresAt time.Time      // 缓存过期时间
}

type cachedBreadth struct {
	breadth   *MarketBreadth // 已缓存的全市场情绪池快照
	expiresAt time.Time      // 缓存过期时间
}

// NewClient 创建带超时控制与内存缓存的免费行情客户端。
func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{Timeout: marketHTTPTimeout},
		snapCache:  map[string]cachedSnapshot{},
		breadCache: map[string]cachedBreadth{},
	}
}

// SetHTTPClientForTest 允许跨包单元测试注入自定义 HTTP 客户端，并返回恢复函数。
func (c *Client) SetHTTPClientForTest(client *http.Client) func() {
	prev := c.httpClient
	c.httpClient = client
	return func() { c.httpClient = prev }
}

// MarketPrefix 根据 6 位 A 股代码推断交易所前缀（sh / sz / bj）。
func MarketPrefix(code string) string {
	switch {
	case strings.HasPrefix(code, "6"), strings.HasPrefix(code, "900"):
		return "sh"
	case strings.HasPrefix(code, "4"), strings.HasPrefix(code, "8"), strings.HasPrefix(code, "92"):
		return "bj"
	default:
		return "sz"
	}
}

// EastMoneySecID 返回东方财富接口使用的 secid（沪市 1.code，深市/北交所 0.code）。
func EastMoneySecID(code, market string) string {
	if market == "" {
		market = MarketPrefix(code)
	}
	if market == "sh" {
		return "1." + code
	}
	return "0." + code
}

// ShanghaiNow 返回当前上海时间，确保盘中/盘后时段判定与交易日一致。
func ShanghaiNow() time.Time {
	return time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600))
}

// SessionState 判断给定上海时间所处的交易阶段。
func SessionState(now time.Time) string {
	if now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
		return "盘后收盘"
	}
	hm := now.Hour()*100 + now.Minute()
	switch {
	case hm >= 915 && hm < 930:
		return "集合竞价"
	case (hm >= 930 && hm <= 1130) || (hm >= 1300 && hm < 1500):
		return "盘中实时"
	case hm > 1130 && hm < 1300:
		return "午间休市"
	default:
		return "盘后收盘"
	}
}

func (c *Client) getBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")
	req.Header.Set("Referer", "https://quote.eastmoney.com/")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, maxMarketResponseBytes))
}

// SearchStock 通过东方财富公开建议接口按代码或名称反查真实 A 股信息。
func (c *Client) SearchStock(ctx context.Context, keyword string) ([]StockInfo, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil
	}
	endpoint := "https://searchapi.eastmoney.com/api/suggest/get?input=" +
		url.QueryEscape(keyword) +
		"&type=14&token=D43BF722C8E33BDC906FB84D85E326E8&count=8"
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		QuotationCodeTable struct {
			Data []struct {
				Code       string `json:"Code"`
				Name       string `json:"Name"`
				Classify   string `json:"Classify"`
				MarketType string `json:"MarketType"`
			} `json:"Data"`
		} `json:"QuotationCodeTable"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	var out []StockInfo
	for _, item := range resp.QuotationCodeTable.Data {
		if item.Classify != "AStock" || len(item.Code) != 6 {
			continue
		}
		mkt := MarketPrefix(item.Code)
		if item.MarketType == "1" {
			mkt = "sh"
		} else if item.MarketType == "2" {
			mkt = "sz"
		}
		out = append(out, StockInfo{
			Code:   item.Code,
			Market: mkt,
			Name:   strings.TrimSpace(item.Name),
		})
	}
	return out, nil
}

// FetchSnapshot 并发拉取个股实时行情、分时、近 20 日 K 线、大盘指数、情绪池、所属板块、龙虎榜与新闻催化。
func (c *Client) FetchSnapshot(ctx context.Context, stock StockInfo, store RegistryStore) (*StockSnapshot, error) {
	now := ShanghaiNow()
	state := SessionState(now)
	cacheTTL := intradaySnapshotTTL
	if state == "盘后收盘" {
		cacheTTL = closedSnapshotTTL
	}
	cacheKey := stock.Code + ":" + state
	c.mu.Lock()
	if cached, ok := c.snapCache[cacheKey]; ok && now.Before(cached.expiresAt) {
		snap := *cached.snap
		c.mu.Unlock()
		slog.Debug("命中行情内存缓存", "code", stock.Code, "session", state)
		return &snap, nil
	}
	c.mu.Unlock()

	if stock.Market == "" {
		stock.Market = MarketPrefix(stock.Code)
	}
	todayStr := now.Format("2006-01-02")

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		quote    LiveQuote
		industry string
		quoteErr error
		indices  []IndexQuote
		intraday *IntradaySummary
		bars     []DailyBar
		sectors  []SectorQuote
		lhb      []DragonTigerItem
		news     []NewsItem
		missing  []string
	)
	recordMissing := func(label string) {
		mu.Lock()
		missing = append(missing, label)
		mu.Unlock()
	}

	// 1：拉取个股实时行情（东财主源 + 腾讯备源）及大盘指数。
	wg.Add(1)
	go func() {
		defer wg.Done()
		q, ind, err := c.fetchEMQuote(ctx, stock)
		idxList, tq, tErr := c.fetchTencentBundle(ctx, stock)
		if len(idxList) > 0 {
			indices = idxList
		} else {
			recordMissing("大盘指数")
		}
		if err == nil && q.Price > 0 {
			quote = q
			industry = ind
			if quote.TradeDate == "" {
				quote.TradeDate = todayStr
			}
		} else if tErr == nil && tq.Price > 0 {
			slog.Warn("东财行情异常，已切腾讯备源", "code", stock.Code, "eastmoney_error", err)
			quote = tq
			if quote.TradeDate == "" {
				quote.TradeDate = todayStr
			}
		} else {
			quoteErr = fmt.Errorf("实时行情不可用(东财: %v; 腾讯: %v)", err, tErr)
		}
	}()

	// 2：拉取近期日 K 线，并持久化已收盘交易日到本地 SQLite。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchDailyBars(ctx, stock, store, todayStr, state == "盘后收盘")
		if err != nil || len(list) == 0 {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "近期日K线", "error", err)
			recordMissing("近期日K线")
			return
		}
		bars = list
	}()

	// 3：拉取所属行业/概念板块实时表现。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchConcepts(ctx, stock)
		if err != nil || len(list) == 0 {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "所属概念板块", "error", err)
			recordMissing("所属概念板块")
			return
		}
		sectors = list
	}()

	// 4：拉取近期龙虎榜。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchDragonTiger(ctx, stock.Code)
		if err == nil {
			lhb = list
		} else {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "龙虎榜", "error", err)
		}
	}()

	// 5：拉取近期个股公告与财经资讯。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchNews(ctx, stock)
		if err != nil {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "近期新闻公告", "error", err)
			recordMissing("近期新闻公告")
			return
		}
		news = list
	}()

	wg.Wait()

	if quoteErr != nil {
		return nil, quoteErr
	}

	// 6：依赖昨收与最新交易日，并发补拉分时走势与全市场情绪池（涨停/炸板/跌停/连板高度）。
	latestDate := todayStr
	if len(bars) > 0 && bars[len(bars)-1].TradeDate != "" {
		latestDate = bars[len(bars)-1].TradeDate
		quote.TradeDate = latestDate
	}
	var breadth *MarketBreadth
	wg.Add(2)
	go func() {
		defer wg.Done()
		intra, err := c.fetchIntraday(ctx, stock, quote.PrevClose, quote.OpenPct)
		if err != nil {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "当日分时", "error", err)
			recordMissing("当日分时")
			return
		}
		intraday = intra
	}()
	go func() {
		defer wg.Done()
		b, err := c.fetchMarketBreadth(ctx, latestDate, indices)
		if err != nil {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "涨停情绪池", "error", err)
			recordMissing("全市场涨停情绪池")
			return
		}
		breadth = b
	}()
	wg.Wait()

	// 7：将新获取到的静态行业与概念回写到本地码表，避免日后重复拉取或询问 AI。
	if industry != "" {
		stock.Industry = industry
	}
	if len(sectors) > 0 {
		names := make([]string, 0, min(maxStoredConcepts, len(sectors)))
		for _, sec := range sectors[:min(maxStoredConcepts, len(sectors))] {
			names = append(names, sec.Name)
		}
		stock.Concepts = names
	}
	if store != nil && stock.Code != "" && stock.Name != "" {
		if err := store.UpsertStock(ctx, stock); err != nil {
			slog.Warn("回写股票行业概念失败", "code", stock.Code, "error", err)
		}
	}

	snap := &StockSnapshot{
		CapturedAt:   now.Format("2006-01-02 15:04"),
		SessionState: state,
		Stock:        stock,
		Quote:        quote,
		Intraday:     intraday,
		RecentBars:   bars,
		Indices:      indices,
		Breadth:      breadth,
		Sectors:      sectors,
		DragonTiger:  lhb,
		News:         news,
		Missing:      missing,
		SourceNote:   "东方财富/腾讯免费公开行情（本地短缓存，不构成投资建议）",
	}
	snap.Features = ExtractFeatures(snap)

	c.mu.Lock()
	c.snapCache[cacheKey] = cachedSnapshot{snap: snap, expiresAt: now.Add(cacheTTL)}
	c.mu.Unlock()
	return snap, nil
}

// fetchEMQuote 从东方财富拉取个股主源实时行情与所属行业；数据缺失时返回错误交由调用方切换腾讯备源。
func (c *Client) fetchEMQuote(ctx context.Context, stock StockInfo) (LiveQuote, string, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/stock/get?secid=%s&fields=f43,f44,f45,f46,f47,f48,f50,f57,f58,f60,f168,f170,f127", secid)
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return LiveQuote{}, "", err
	}
	var resp struct {
		Data *struct {
			F43  float64 `json:"f43"`  // 现价 * 100
			F44  float64 `json:"f44"`  // 最高 * 100
			F45  float64 `json:"f45"`  // 最低 * 100
			F46  float64 `json:"f46"`  // 今开 * 100
			F48  float64 `json:"f48"`  // 成交额（元）
			F50  float64 `json:"f50"`  // 量比 * 100
			F60  float64 `json:"f60"`  // 昨收 * 100
			F127 string  `json:"f127"` // 所属行业
			F168 float64 `json:"f168"` // 换手率 * 100
			F170 float64 `json:"f170"` // 涨跌幅 * 100
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil || resp.Data.F43 <= 0 {
		return LiveQuote{}, "", errors.New("东财个股行情为空")
	}
	d := resp.Data
	prev := d.F60 / 100
	open := d.F46 / 100
	high := d.F44 / 100
	low := d.F45 / 100
	price := d.F43 / 100
	q := LiveQuote{
		Price:       price,
		PrevClose:   prev,
		Open:        open,
		High:        high,
		Low:         low,
		PctChg:      round2(d.F170 / 100),
		Turnover:    round2(d.F168 / 100),
		VolumeRatio: round2(d.F50 / 100),
		AmountYi:    round2(d.F48 / 1e8),
	}
	if prev > 0 {
		q.OpenPct = round2((open - prev) / prev * 100)
		q.HighPct = round2((high - prev) / prev * 100)
		q.LowPct = round2((low - prev) / prev * 100)
	}
	return q, strings.TrimSpace(d.F127), nil
}

// fetchTencentBundle 单次请求同时获取大盘四大宽基指数和个股备用实时行情。
func (c *Client) fetchTencentBundle(ctx context.Context, stock StockInfo) ([]IndexQuote, LiveQuote, error) {
	sym := stock.Market + stock.Code
	endpoint := fmt.Sprintf("https://qt.gtimg.cn/q=%s,sh000001,sz399001,sz399006,sh000688", sym)
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return nil, LiveQuote{}, err
	}
	indexNames := map[string]string{
		"sh000001": "上证指数",
		"sz399001": "深证成指",
		"sz399006": "创业板指",
		"sh000688": "科创50",
	}
	order := []string{"sh000001", "sz399001", "sz399006", "sh000688"}
	parsedIdx := map[string]IndexQuote{}
	var stockQuote LiveQuote

	for _, line := range strings.Split(string(raw), ";") {
		line = strings.TrimSpace(line)
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimPrefix(strings.TrimSpace(line[:eq]), "v_")
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"`)
		fields := strings.Split(val, "~")
		if len(fields) < 40 {
			continue
		}
		price := parseFloat(fields[3])
		prev := parseFloat(fields[4])
		open := parseFloat(fields[5])
		pct := parseFloat(fields[32])
		high := parseFloat(fields[33])
		low := parseFloat(fields[34])
		amountWan := parseFloat(fields[37])
		turnover := parseFloat(fields[38])
		volRatio := 0.0
		if len(fields) > 49 {
			volRatio = parseFloat(fields[49])
		}
		if name, isIdx := indexNames[key]; isIdx && price > 0 {
			parsedIdx[key] = IndexQuote{
				Code:     key[2:],
				Name:     name,
				Price:    round2(price),
				PctChg:   round2(pct),
				AmountYi: round2(amountWan / 10000),
			}
			continue
		}
		if key == sym && price > 0 {
			stockQuote = LiveQuote{
				Price:       price,
				PrevClose:   prev,
				Open:        open,
				High:        high,
				Low:         low,
				PctChg:      round2(pct),
				Turnover:    round2(turnover),
				VolumeRatio: round2(volRatio),
				AmountYi:    round2(amountWan / 10000),
			}
			if prev > 0 {
				stockQuote.OpenPct = round2((open - prev) / prev * 100)
				stockQuote.HighPct = round2((high - prev) / prev * 100)
				stockQuote.LowPct = round2((low - prev) / prev * 100)
			}
		}
	}
	indices := make([]IndexQuote, 0, len(order))
	for _, k := range order {
		if item, ok := parsedIdx[k]; ok {
			indices = append(indices, item)
		}
	}
	return indices, stockQuote, nil
}

// fetchDailyBars 结合本地 SQLite 历史收盘缓存增量拉取近期日 K 线；远端失败时退回本地已有缓存。
func (c *Client) fetchDailyBars(ctx context.Context, stock StockInfo, store RegistryStore, todayStr string, isClosed bool) ([]DailyBar, error) {
	var cached []DailyBar
	if store != nil {
		var cacheErr error
		cached, cacheErr = store.GetRecentBars(ctx, stock.Code, defaultRecentBarDays)
		if cacheErr != nil {
			slog.Debug("读取本地日K缓存失败", "code", stock.Code, "error", cacheErr)
		}
	}
	limit := defaultRecentBarDays
	// 本地已缓存足够历史收盘日 K 时，只增量拉取最近 5 天，减少网络负载。
	if len(cached) >= minCachedBarThreshold {
		limit = incrementalBarDays
	}
	fresh, err := c.fetchEMKlines(ctx, stock, limit)
	if err != nil || len(fresh) == 0 {
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	// 仅把已收盘的历史交易日持久化到本地 SQLite；盘中未收盘的当日 K 线暂不作为定稿写库。
	if store != nil {
		var toSave []DailyBar
		for _, bar := range fresh {
			if bar.TradeDate < todayStr || isClosed {
				toSave = append(toSave, bar)
			}
		}
		if len(toSave) > 0 {
			if err := store.SaveDailyBars(ctx, stock.Code, toSave); err != nil {
				slog.Warn("历史日K落库失败", "code", stock.Code, "error", err)
			} else {
				slog.Debug("历史日K已落库", "code", stock.Code, "count", len(toSave))
			}
		}
	}
	// 合并本地历史缓存与最新拉取数据，按交易日升序去重。
	merged := map[string]DailyBar{}
	for _, b := range cached {
		merged[b.TradeDate] = b
	}
	for _, b := range fresh {
		merged[b.TradeDate] = b
	}
	dates := make([]string, 0, len(merged))
	for d := range merged {
		dates = append(dates, d)
	}
	sortStrings(dates)
	if len(dates) > defaultRecentBarDays {
		dates = dates[len(dates)-defaultRecentBarDays:]
	}
	out := make([]DailyBar, 0, len(dates))
	for _, d := range dates {
		out = append(out, merged[d])
	}
	return out, nil
}

func (c *Client) fetchEMKlines(ctx context.Context, stock StockInfo, limit int) ([]DailyBar, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2his.eastmoney.com/api/qt/stock/kline/get?secid=%s&fields1=f1,f2,f3,f4,f5,f6&fields2=f51,f52,f53,f54,f55,f56,f57,f58,f59,f60,f61&klt=101&fqt=1&end=20500101&lmt=%d", secid, limit)
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			Klines []string `json:"klines"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil {
		return nil, errors.New("东财日 K 数据为空")
	}
	bars := make([]DailyBar, 0, len(resp.Data.Klines))
	for _, row := range resp.Data.Klines {
		parts := strings.Split(row, ",")
		if len(parts) < 11 {
			continue
		}
		bars = append(bars, DailyBar{
			TradeDate: parts[0],
			Open:      parseFloat(parts[1]),
			Close:     parseFloat(parts[2]),
			High:      parseFloat(parts[3]),
			Low:       parseFloat(parts[4]),
			Volume:    parseFloat(parts[5]),
			Amount:    parseFloat(parts[6]),
			PctChg:    round2(parseFloat(parts[8])),
			Turnover:  round2(parseFloat(parts[10])),
		})
	}
	return bars, nil
}

// fetchIntraday 拉取当日分钟级分时序列，并计算涨停触及、炸板回落及早午盘强弱变化摘要。
func (c *Client) fetchIntraday(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2his.eastmoney.com/api/qt/stock/trends2/get?secid=%s&fields1=f1,f2,f3,f4,f5,f6,f7,f8&fields2=f51,f52,f53,f54,f55,f56,f57,f58&ndays=1", secid)
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			PreClose float64  `json:"preClose"`
			Trends   []string `json:"trends"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil || len(resp.Data.Trends) == 0 {
		return nil, errors.New("当日分时数据为空")
	}
	if prevClose <= 0 {
		prevClose = resp.Data.PreClose
	}
	if prevClose <= 0 {
		return nil, errors.New("缺少昨收参考价")
	}
	limitPct := 10.0
	if strings.Contains(strings.ToUpper(stock.Name), "ST") {
		limitPct = 5.0
	} else if strings.HasPrefix(stock.Code, "30") || strings.HasPrefix(stock.Code, "68") {
		limitPct = 20.0
	} else if stock.Market == "bj" {
		limitPct = 30.0
	}

	var highPrice, lowPrice, lastPrice, morningClose float64
	var highTime, lowTime string
	lowPrice = math.MaxFloat64
	for _, row := range resp.Data.Trends {
		parts := strings.Split(row, ",")
		if len(parts) < 3 {
			continue
		}
		ts := parts[0]
		price := parseFloat(parts[2])
		if price <= 0 {
			continue
		}
		if price > highPrice {
			highPrice = price
			highTime = shortClock(ts)
		}
		if price < lowPrice {
			lowPrice = price
			lowTime = shortClock(ts)
		}
		if strings.HasSuffix(ts, "11:30") {
			morningClose = price
		}
		lastPrice = price
	}
	if lastPrice <= 0 {
		return nil, errors.New("无有效分时价格")
	}
	highPct := round2((highPrice - prevClose) / prevClose * 100)
	lowPct := round2((lowPrice - prevClose) / prevClose * 100)
	lastPct := round2((lastPrice - prevClose) / prevClose * 100)
	hitLimit := highPct >= limitPct-0.25
	brokenLimit := hitLimit && lastPct < limitPct-0.35
	pullback := round2(highPct - lastPct)
	rebound := round2(lastPct - lowPct)

	var desc []string
	desc = append(desc, fmt.Sprintf("今开 %+.2f%%", openPct))
	desc = append(desc, fmt.Sprintf("日内最高 %+.2f%%（%s）、最低 %+.2f%%（%s）", highPct, highTime, lowPct, lowTime))
	if brokenLimit {
		desc = append(desc, fmt.Sprintf("盘中触及涨停后炸板回落，现较最高点回撤 %.2f 个百分点", pullback))
	} else if hitLimit {
		desc = append(desc, "封住涨停板")
	} else if pullback >= 3.0 {
		desc = append(desc, fmt.Sprintf("盘中明显冲高回落（较最高点回撤 %.2f 个百分点）", pullback))
	} else if rebound >= 3.0 {
		desc = append(desc, fmt.Sprintf("盘中探底回升（较最低点反弹 %.2f 个百分点）", rebound))
	}
	if morningClose > 0 {
		amPct := round2((morningClose - prevClose) / prevClose * 100)
		if lastPct-amPct >= 1.5 {
			desc = append(desc, fmt.Sprintf("午后走强（午盘 %+.2f%% → 最新 %+.2f%%）", amPct, lastPct))
		} else if amPct-lastPct >= 1.5 {
			desc = append(desc, fmt.Sprintf("午后走弱（午盘 %+.2f%% → 最新 %+.2f%%）", amPct, lastPct))
		}
	}

	return &IntradaySummary{
		PointsCount:         len(resp.Data.Trends),
		LimitUpPct:          limitPct,
		HitLimitUp:          hitLimit,
		BrokenLimitUp:       brokenLimit,
		PullbackFromHighPct: pullback,
		ReboundFromLowPct:   rebound,
		Summary:             strings.Join(desc, "；"),
	}, nil
}

// fetchConcepts 拉取个股所属行业与概念板块涨跌，并过滤融资融券等非题材干扰标签。
func (c *Client) fetchConcepts(ctx context.Context, stock StockInfo) ([]SectorQuote, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/slist/get?spt=3&pi=0&pz=10&po=1&np=1&fields=f12,f14,f3&secid=%s", secid)
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			Diff []struct {
				F12 string  `json:"f12"`
				F14 string  `json:"f14"`
				F3  float64 `json:"f3"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil {
		return nil, errors.New("概念板块数据为空")
	}
	out := make([]SectorQuote, 0, len(resp.Data.Diff))
	for _, item := range resp.Data.Diff {
		name := strings.TrimSpace(item.F14)
		// 过滤泛概念干扰项（如融资融券、深股通、转融券等），突出真正题材与行业板块。
		if name == "" || strings.Contains(name, "融券") || strings.Contains(name, "股通") || strings.Contains(name, "富时") || strings.Contains(name, "MSCI") || strings.Contains(name, "标准普尔") || strings.Contains(name, "板块") && strings.HasPrefix(name, "昨日") {
			continue
		}
		out = append(out, SectorQuote{
			Code:   item.F12,
			Name:   name,
			PctChg: round2(item.F3 / 100),
		})
		if len(out) >= 6 {
			break
		}
	}
	return out, nil
}

// fetchMarketBreadth 并发拉取全市场涨停、炸板与跌停池统计，并在内存按交易日短周期缓存。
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

	ztURL := fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=10&sort=lbc:desc&date=%s", dateCompact)
	zbURL := fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZBPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=5&sort=zbc:desc&date=%s", dateCompact)
	dtURL := fmt.Sprintf("https://push2ex.eastmoney.com/getTopicDTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=5&sort=fund:asc&date=%s", dateCompact)

	var (
		wg       sync.WaitGroup
		ztCount  int
		zbCount  int
		dtCount  int
		maxLBC   int
		leaders  []string
		ztLoaded bool
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		raw, err := c.getBytes(ctx, ztURL)
		if err != nil {
			return
		}
		var resp struct {
			Data *struct {
				TC   int `json:"tc"`
				Pool []struct {
					Name string `json:"n"`
					LBC  int    `json:"lbc"`
					HYBK string `json:"hybk"`
				} `json:"pool"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Data != nil {
			ztLoaded = true
			ztCount = resp.Data.TC
			for _, p := range resp.Data.Pool {
				if p.LBC > maxLBC {
					maxLBC = p.LBC
				}
				if len(leaders) < 3 && p.LBC >= 2 {
					label := fmt.Sprintf("%s(%d板", p.Name, p.LBC)
					if p.HYBK != "" {
						label += "/" + p.HYBK
					}
					leaders = append(leaders, label+")")
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		raw, err := c.getBytes(ctx, zbURL)
		if err != nil {
			return
		}
		var resp struct {
			Data *struct {
				TC int `json:"tc"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Data != nil {
			zbCount = resp.Data.TC
		}
	}()
	go func() {
		defer wg.Done()
		raw, err := c.getBytes(ctx, dtURL)
		if err != nil {
			return
		}
		var resp struct {
			Data *struct {
				TC int `json:"tc"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Data != nil {
			dtCount = resp.Data.TC
		}
	}()
	wg.Wait()

	if !ztLoaded {
		return nil, errors.New("涨停情绪池暂不可用")
	}
	brokenRate := 0.0
	if ztCount+zbCount > 0 {
		brokenRate = round2(float64(zbCount) / float64(ztCount+zbCount) * 100)
	}
	totalYi := 0.0
	for _, idx := range indices {
		if idx.Code == "000001" || idx.Code == "399001" {
			totalYi += idx.AmountYi
		}
	}
	b := &MarketBreadth{
		TradeDate:        tradeDate,
		LimitUpCount:     ztCount,
		BrokenBoardCount: zbCount,
		LimitDownCount:   dtCount,
		BrokenRatePct:    brokenRate,
		MaxConsecutive:   maxLBC,
		HighLeaders:      leaders,
		TotalAmountYi:    round2(totalYi),
	}
	c.mu.Lock()
	c.breadCache[dateCompact] = cachedBreadth{breadth: b, expiresAt: now.Add(60 * time.Second)}
	c.mu.Unlock()
	return b, nil
}

func (c *Client) fetchDragonTiger(ctx context.Context, code string) ([]DragonTigerItem, error) {
	filter := url.QueryEscape(fmt.Sprintf(`(SECURITY_CODE="%s")`, code))
	endpoint := "https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_DAILYBILLBOARD_DETAILSNEW&columns=SECURITY_CODE,TRADE_DATE,EXPLANATION,BILLBOARD_NET_AMT,BILLBOARD_BUY_AMT&pageNumber=1&pageSize=3&sortColumns=TRADE_DATE&sortTypes=-1&filter=" + filter
	raw, err := c.getBytes(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Result *struct {
			Data []struct {
				TradeDate string  `json:"TRADE_DATE"`
				Reason    string  `json:"EXPLANATION"`
				NetAmt    float64 `json:"BILLBOARD_NET_AMT"`
				BuyAmt    float64 `json:"BILLBOARD_BUY_AMT"`
			} `json:"data"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Result == nil {
		return nil, nil
	}
	cutoff := ShanghaiNow().AddDate(0, 0, -45).Format("2006-01-02")
	var out []DragonTigerItem
	for _, row := range resp.Result.Data {
		d := row.TradeDate
		if len(d) >= 10 {
			d = d[:10]
		}
		if d < cutoff {
			continue
		}
		out = append(out, DragonTigerItem{
			TradeDate:   d,
			Reason:      strings.TrimSpace(row.Reason),
			NetBuyWan:   round2(row.NetAmt / 1e4),
			BuyTotalWan: round2(row.BuyAmt / 1e4),
		})
	}
	return out, nil
}

func (c *Client) fetchNews(ctx context.Context, stock StockInfo) ([]NewsItem, error) {
	var (
		wg   sync.WaitGroup
		anns []NewsItem
		cms  []NewsItem
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		endpoint := fmt.Sprintf("https://np-anotice-stock.eastmoney.com/api/security/ann?sr=-1&page_size=4&page_index=1&ann_type=A&stock_list=%s", stock.Code)
		raw, err := c.getBytes(ctx, endpoint)
		if err != nil {
			return
		}
		var resp struct {
			Data struct {
				List []struct {
					Title      string `json:"title"`
					NoticeDate string `json:"notice_date"`
				} `json:"list"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil {
			for _, item := range resp.Data.List {
				d := item.NoticeDate
				if len(d) >= 10 {
					d = d[:10]
				}
				if title := strings.TrimSpace(item.Title); title != "" {
					anns = append(anns, NewsItem{Title: title, PublishedAt: d, Kind: "公告"})
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		kw := stock.Name
		if kw == "" {
			kw = stock.Code
		}
		paramJSON, _ := json.Marshal(map[string]any{
			"uid": "", "keyword": kw, "type": []string{"cmsArticleWebOld"},
			"client": "web", "clientType": "web", "clientVersion": "curr",
			"param": map[string]any{
				"cmsArticleWebOld": map[string]any{
					"searchScope": "default", "sort": "default", "pageIndex": 1, "pageSize": 5, "preTag": "", "postTag": "",
				},
			},
		})
		endpoint := "https://search-api-web.eastmoney.com/search/jsonp?cb=j&param=" + url.QueryEscape(string(paramJSON))
		raw, err := c.getBytes(ctx, endpoint)
		if err != nil {
			return
		}
		text := strings.TrimSpace(string(raw))
		if idx := strings.IndexByte(text, '('); idx >= 0 && strings.HasSuffix(text, ")") {
			text = text[idx+1 : len(text)-1]
		}
		var resp struct {
			Result struct {
				Articles []struct {
					Title string `json:"title"`
					Date  string `json:"date"`
				} `json:"cmsArticleWebOld"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(text), &resp) == nil {
			for _, item := range resp.Result.Articles {
				d := item.Date
				if len(d) >= 10 {
					d = d[:10]
				}
				if title := strings.TrimSpace(item.Title); title != "" {
					cms = append(cms, NewsItem{Title: title, PublishedAt: d, Kind: "资讯"})
				}
			}
		}
	}()
	wg.Wait()

	seen := map[string]bool{}
	var merged []NewsItem
	for _, item := range append(anns, cms...) {
		if seen[item.Title] {
			continue
		}
		seen[item.Title] = true
		merged = append(merged, item)
		if len(merged) >= 6 {
			break
		}
	}
	return merged, nil
}

func parseFloat(s string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func shortClock(ts string) string {
	if _, clock, ok := strings.Cut(ts, " "); ok && len(clock) >= 5 {
		return clock[:5]
	}
	return ts
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
