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

	"stock-dojo/internal/utils"
)

// 行情客户端超时、缓存周期与拉取条数常量。
const (
	marketHTTPTimeout        = 6 * time.Second  // 单次外部行情 HTTP 请求超时上限
	maxMarketResponseBytes   = 2 << 20          // 单次行情响应体最大读取字节数（2 MiB）
	intradaySnapshotTTL      = 45 * time.Second // 盘中或午休阶段的个股快照内存缓存时长
	closedSnapshotTTL        = 8 * time.Minute  // 盘后收盘阶段的个股快照内存缓存时长
	defaultRecentBarDays     = 20               // 默认拉取并展示的近期日 K 线交易日数
	minCachedBarThreshold    = 15               // 本地已缓存日 K 达到该天数后改为增量拉取
	incrementalBarDays       = 5                // 增量拉取最近交易日的 K 线天数
	maxStoredConcepts        = 6                // 回写本地码表时最多保留的核心概念数量
	defaultMarketHTTPWorkers = 8                // 面向第三方公开行情源的全局最大并发度
	defaultMarketHTTPGap     = 15 * time.Millisecond
)

// Client 聚合免费公开 A 股接口（东方财富为主源、腾讯为备源）及可选同花顺扶摇官方主源，并提供短周期内存缓存、有界并发池与调用耗时观测。
type Client struct {
	breakers              map[string]*utils.Breaker   // 初始化后只读，按行情源隔离故障
	httpClient            *http.Client                // 带超时控制的行情 HTTP 客户端
	httpPool              *utils.Pool                 // 跨请求共享的第三方 HTTP 有界并发与平滑限速池
	fuyaoPool             *utils.Pool                 // 同花顺扶摇专属平滑并发池（遵循官方 QPS 限流约束）
	metrics               *utils.MetricsRegistry      // 第三方行情接口耗时、缓存命中与失败率指标注册表
	mu                    sync.Mutex                  // 保护内存缓存与扶摇密钥/熔断状态读写的互斥锁
	fuyaoAPIKey           string                      // 同花顺扶摇官方 API Key（仅内存持有，严禁写日志）
	fuyaoDailyLimitedDate string                      // 触发扶摇日限额时的上海日期（YYYY-MM-DD），当日自动熔断降级
	snapCache             map[string]cachedSnapshot   // 个股多维快照短周期缓存（键为 代码:时段）
	breadCache            map[string]cachedBreadth    // 全市场涨停情绪池短周期缓存（键为 YYYYMMDD）
	lhbBoardCache         *cachedLHBBoard             // 扶摇全市场龙虎榜短周期缓存（1 次拉全市场，多股共享 0ms 命中）
	thsIndustryCache      *cachedTHSIndustries        // 扶摇同花顺行业指数目录长周期缓存（12 小时）
	monitorCache          *cachedAbnormalMonitors     // 扶摇交易所严重异动与重点监控长周期缓存（6 小时）
	ladderCache           *cachedLimitUpLadder        // 扶摇连板天梯短周期缓存
	topicPoolCache        *cachedTopicPools           // 涨跌停情绪池短周期缓存（25 秒，保护高频自刷配额）
	datedTopicCache       map[string]cachedPoolStocks // 短期缓存完整单日涨停与炸板名单
	hotStockCache         *cachedPoolStocks           // 扶摇热股与飙升榜短周期缓存（30 秒）
	hotIndCache           *cachedHotSectors           // 扶摇领涨行业快照短周期缓存（30 秒）
	stockIndMap           map[string]string           // 股票代码 -> 同花顺行业名静态映射缓存
	anomalyCache          map[string]cachedAnomaly    // 股票代码 -> 当日异动解读短周期缓存（45 秒）
	intradayCache         map[string]cachedIntraday   // 股票代码 -> 当日分时短周期缓存（55 秒，防止高频自刷触发反爬）
}

type cachedIntraday struct {
	summary   *IntradaySummary
	points    []IntradayPoint
	expiresAt time.Time
}

type cachedTopicPools struct {
	tradeDate string
	bundle    *TopicPoolBundle
	expiresAt time.Time
}

type cachedPoolStocks struct {
	items     []PoolStock
	expiresAt time.Time
}

type cachedHotSectors struct {
	items     []HotSector
	expiresAt time.Time
}

type cachedAnomaly struct {
	item      StockAnomaly
	expiresAt time.Time
}

type cachedAbnormalMonitors struct {
	byCode    map[string]AbnormalMonitorItem
	expiresAt time.Time
}

type cachedLimitUpLadder struct {
	ladder    *LimitUpLadder
	expiresAt time.Time
}

type cachedLHBBoard struct {
	byCode    map[string][]DragonTigerItem
	seeds     []PoolStock
	expiresAt time.Time
}

type cachedTHSIndustries struct {
	items     []thsIndexItem
	expiresAt time.Time
}

type thsIndexItem struct {
	THSCode string `json:"thscode"`
	Name    string `json:"name"`
}

type cachedSnapshot struct {
	snap      *StockSnapshot // 已缓存的个股盘面快照
	expiresAt time.Time      // 缓存过期时间
}

type cachedBreadth struct {
	breadth   *MarketBreadth // 已缓存的全市场情绪池快照
	expiresAt time.Time      // 缓存过期时间
}

// NewClient 创建带超时控制、内存缓存、并发池与耗时可观测能力的行情客户端。
func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{Timeout: marketHTTPTimeout},
		httpPool:   utils.NewRateLimitedPool(defaultMarketHTTPWorkers, defaultMarketHTTPGap),
		fuyaoPool:  utils.NewRateLimitedPool(fuyaoDefaultWorkers, fuyaoMinRequestGap),
		metrics:    utils.NewMetricsRegistry(),
		snapCache:  map[string]cachedSnapshot{},
		breadCache: map[string]cachedBreadth{},
	}
}

// Metrics 返回行情客户端内置的第三方接口耗时指标注册表，供看板监控与 DuckDB 落盘复用。
func (c *Client) Metrics() *utils.MetricsRegistry {
	if c == nil {
		return nil
	}
	return c.metrics
}

// HTTPPool 返回共享的第三方 HTTP 并发控制器，便于上层批处理复用同一限流边界。
func (c *Client) HTTPPool() *utils.Pool {
	if c == nil {
		return nil
	}
	return c.httpPool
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
	return c.observedGet(ctx, inferProvider(rawURL), "raw", "", rawURL)
}

func inferProvider(rawURL string) string {
	switch {
	case strings.Contains(rawURL, "gtimg.cn"):
		return "tencent"
	case strings.Contains(rawURL, "sina.cn") || strings.Contains(rawURL, "sinajs.cn"):
		return "sina"
	case strings.Contains(rawURL, "eastmoney.com"):
		return "eastmoney"
	default:
		return "external"
	}
}

// observedGet 通过共享有界并发池执行第三方 HTTP GET，统一采集耗时、状态码、字节数与慢响应/失败日志。
func (c *Client) observedGet(ctx context.Context, provider, endpoint, target, rawURL string) (_ []byte, resultErr error) {
	if c.httpPool != nil {
		if err := c.httpPool.Acquire(ctx); err != nil {
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: provider,
				Endpoint: endpoint,
				Target:   target,
				Err:      err,
			})
			return nil, err
		}
		defer c.httpPool.Release()
	}

	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: provider,
			Endpoint: endpoint,
			Target:   target,
			Duration: time.Since(started),
			Err:      err,
		})
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36")
	if strings.Contains(rawURL, "eastmoney.com") {
		req.Header.Set("Referer", "https://quote.eastmoney.com/")
	}
	// 东财历史/分时节点（push2his）对长连接复用风控严格，关闭 Keep-Alive 降低 EOF 概率。
	if strings.Contains(rawURL, "push2his.eastmoney.com") {
		req.Close = true
	}

	finish, err := c.breakers[provider].Begin(time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { finish(utils.ClassifyDependencyFailure(resultErr)) }()

	res, err := c.httpClient.Do(req)
	if err != nil {
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: provider,
			Endpoint: endpoint,
			Target:   target,
			Duration: time.Since(started),
			Err:      err,
		})
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		statusErr := utils.StatusError(res)
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider:   provider,
			Endpoint:   endpoint,
			Target:     target,
			StatusCode: res.StatusCode,
			Duration:   time.Since(started),
			Err:        statusErr,
		})
		return nil, statusErr
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, maxMarketResponseBytes))
	c.metrics.Observe(ctx, utils.CallObservation{
		Provider:   provider,
		Endpoint:   endpoint,
		Target:     target,
		StatusCode: res.StatusCode,
		Bytes:      len(body),
		Duration:   time.Since(started),
		Err:        err,
	})
	return body, err
}

// SetBreakerConfig 在服务启动阶段按行情源配置独立熔断器。
func (c *Client) SetBreakerConfig(config utils.BreakerConfig) {
	c.breakers = make(map[string]*utils.Breaker)
	for _, provider := range []string{"fuyao", "eastmoney", "tencent", "sina"} {
		c.breakers[provider] = &utils.Breaker{Config: config}
	}
}

// BreakerStatus 返回各行情源的冷却截止时刻。
func (c *Client) BreakerStatus() map[string]time.Time {
	status := map[string]time.Time{}
	for provider, breaker := range c.breakers {
		if until := breaker.OpenUntil(); !until.IsZero() {
			status[provider] = until
		}
	}
	return status
}

// SearchStock 优先通过同花顺扶摇（若已配置），否则通过东方财富公开建议接口按代码或名称反查真实 A 股信息。
func (c *Client) SearchStock(ctx context.Context, keyword string) ([]StockInfo, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil
	}
	if c.HasFuyao() {
		if hits, err := c.fuyaoSearchStock(ctx, keyword); err == nil && len(hits) > 0 {
			return hits, nil
		}
	}
	endpoint := "https://searchapi.eastmoney.com/api/suggest/get?input=" +
		url.QueryEscape(keyword) +
		"&type=14&token=D43BF722C8E33BDC906FB84D85E326E8&count=8"
	raw, err := c.observedGet(ctx, "eastmoney", "search_stock", keyword, endpoint)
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

	// 6：提前与第 1 波并发拉取当日分时走势，避免等待新闻/龙虎榜造成的额外 RTT 阻塞。
	wg.Add(1)
	go func() {
		defer wg.Done()
		intra, _, err := c.FetchIntradaySeries(ctx, stock, 0, 0)
		if err != nil {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "当日分时", "error", err)
			recordMissing("当日分时")
			return
		}
		intraday = intra
	}()

	wg.Wait()

	if quoteErr != nil {
		return nil, quoteErr
	}

	// 7：依赖最新交易日与指数成交额拉取全市场情绪池（命中 60s 内存缓存时 0ms 返回）。
	latestDate := todayStr
	if len(bars) > 0 && bars[len(bars)-1].TradeDate != "" {
		latestDate = bars[len(bars)-1].TradeDate
		quote.TradeDate = latestDate
	}
	var breadth *MarketBreadth
	if b, err := c.fetchMarketBreadth(ctx, latestDate, indices); err != nil {
		slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "涨停情绪池", "error", err)
		recordMissing("全市场涨停情绪池")
	} else {
		breadth = b
	}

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
	raw, err := c.observedGet(ctx, "eastmoney", "stock_quote", stock.Code, endpoint)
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
	raw, err := c.observedGet(ctx, "tencent", "indices_and_quote", stock.Code, endpoint)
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
	raw, err := c.observedGet(ctx, "eastmoney", "daily_kline", stock.Code, endpoint)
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

// FetchIntradaySeries 按 55 秒按股缓存拉取当日分时并精确计算 VWAP；优先新浪 5 分钟分时（稳定无 501/EOF），失败依次降级腾讯与东财。
func (c *Client) FetchIntradaySeries(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, []IntradayPoint, error) {
	return c.fetchIntradaySeries(ctx, stock, prevClose, openPct, "")
}

// FetchIntradaySeriesForDate 仅返回与指定交易日相符的分钟走势；错日或无日期时继续尝试备源。
func (c *Client) FetchIntradaySeriesForDate(ctx context.Context, stock StockInfo, prevClose, openPct float64, tradeDate string) (*IntradaySummary, []IntradayPoint, error) {
	if _, err := time.Parse(time.DateOnly, tradeDate); err != nil {
		return nil, nil, fmt.Errorf("分时查询交易日无效: %w", err)
	}
	return c.fetchIntradaySeries(ctx, stock, prevClose, openPct, tradeDate)
}

// fetchIntradaySeries 按源顺序取首个匹配交易日的分时数据，兼容未指定日期的调用方。
func (c *Client) fetchIntradaySeries(ctx context.Context, stock StockInfo, prevClose, openPct float64, expectedDate string) (*IntradaySummary, []IntradayPoint, error) {
	now := ShanghaiNow()
	code := ExtractCode(stock.Code)
	c.mu.Lock()
	if c.intradayCache != nil {
		if cached, ok := c.intradayCache[code]; ok && now.Before(cached.expiresAt) &&
			(expectedDate == "" || cached.summary.TradeDate == expectedDate) {
			sumCopy := *cached.summary
			ptsCopy := append([]IntradayPoint(nil), cached.points...)
			c.mu.Unlock()
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: "memory",
				Endpoint: "intraday",
				Target:   code,
				Cached:   true,
			})
			return &sumCopy, ptsCopy, nil
		}
	}
	c.mu.Unlock()

	saveCache := func(sum *IntradaySummary, pts []IntradayPoint) {
		if sum == nil || len(pts) == 0 || code == "" {
			return
		}
		ttl := 55 * time.Second
		if SessionState(now) == "盘后收盘" {
			ttl = 10 * time.Minute
		}
		sumCopy := *sum
		ptsCopy := append([]IntradayPoint(nil), pts...)
		c.mu.Lock()
		if c.intradayCache == nil {
			c.intradayCache = map[string]cachedIntraday{}
		}
		c.intradayCache[code] = cachedIntraday{
			summary:   &sumCopy,
			points:    ptsCopy,
			expiresAt: now.Add(ttl),
		}
		c.mu.Unlock()
	}

	type source func(context.Context, StockInfo, float64, float64) (*IntradaySummary, []IntradayPoint, error)
	var lastErr error
	for _, fetch := range []source{c.fetchSinaIntraday, c.fetchTencentIntraday, c.fetchEMIntraday} {
		summary, points, err := fetch(ctx, stock, prevClose, openPct)
		if err != nil {
			lastErr = err
			continue
		}
		if summary == nil || len(points) == 0 || (expectedDate != "" && summary.TradeDate != expectedDate) {
			lastErr = errors.New("没有指定交易日的分时数据")
			continue
		}
		saveCache(summary, points)
		return summary, points, nil
	}
	return nil, nil, lastErr
}

// fetchSinaIntraday 从新浪公开 5 分钟 K 线接口拉取当日分时（含每 5 分钟成交量与成交额，可精确累计 VWAP 均价，稳定不触发 501/EOF）。
func (c *Client) fetchSinaIntraday(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, []IntradayPoint, error) {
	mkt := stock.Market
	if mkt == "" {
		mkt = MarketPrefix(stock.Code)
	}
	if mkt == "bj" {
		return nil, nil, errors.New("新浪分时暂不覆盖北交所")
	}
	sym := mkt + stock.Code
	endpoint := "https://quotes.sina.cn/cn/api/jsonp_v2.php/var/CN_MarketDataService.getKLineData?symbol=" + sym + "&scale=5&ma=no&datalen=52"
	raw, err := c.observedGet(ctx, "sina", "intraday", stock.Code, endpoint)
	if err != nil {
		return nil, nil, err
	}
	text := string(raw)
	start := strings.IndexByte(text, '[')
	end := strings.LastIndexByte(text, ']')
	if start < 0 || end <= start {
		return nil, nil, errors.New("新浪分时响应格式无效")
	}
	var rows []struct {
		Day    string `json:"day"`
		Open   string `json:"open"`
		High   string `json:"high"`
		Low    string `json:"low"`
		Close  string `json:"close"`
		Volume string `json:"volume"`
		Amount string `json:"amount"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &rows); err != nil || len(rows) == 0 {
		return nil, nil, errors.New("新浪分时解析为空")
	}

	latestDay := ""
	if len(rows[len(rows)-1].Day) >= 10 {
		latestDay = rows[len(rows)-1].Day[:10]
	}
	if latestDay == "" {
		return nil, nil, errors.New("新浪分时缺少交易日期")
	}
	// 若调用方未提供昨收价，优先取上一交易日最后一根 5 分钟 K 线的收盘价作为精准昨收。
	if prevClose <= 0 {
		for i := len(rows) - 1; i >= 0; i-- {
			if len(rows[i].Day) >= 10 && rows[i].Day[:10] < latestDay {
				if p := parseFloat(rows[i].Close); p > 0 {
					prevClose = p
					break
				}
			}
		}
	}

	points := make([]IntradayPoint, 0, 48)
	var cumVolShares, cumAmt float64
	for _, r := range rows {
		if len(r.Day) < 16 || r.Day[:10] != latestDay {
			continue
		}
		price := parseFloat(r.Close)
		if price <= 0 {
			continue
		}
		if prevClose <= 0 {
			prevClose = parseFloat(r.Open)
			if prevClose <= 0 {
				prevClose = price
			}
		}
		volShares := parseFloat(r.Volume) // 新浪 volume 单位为股
		amt := parseFloat(r.Amount)       // 成交额单位为元
		cumVolShares += volShares
		cumAmt += amt
		avgP := price
		if cumVolShares > 0 && cumAmt > 0 {
			avgP = cumAmt / cumVolShares
		}
		points = append(points, IntradayPoint{
			Minute:   r.Day[11:16],
			Price:    round2(price),
			AvgPrice: round2(avgP),
			Volume:   round2(volShares / 100),
			Amount:   round2(amt),
			PctChg:   round2((price - prevClose) / prevClose * 100),
		})
	}
	if len(points) == 0 {
		return nil, nil, errors.New("新浪分时当日数据为空")
	}
	summary := SummarizeIntradayPoints(stock, points, prevClose, openPct)
	if summary != nil {
		summary.TradeDate = latestDay
	}
	return summary, points, nil
}

// fetchTencentIntraday 从腾讯公开分钟接口拉取当日分时（含累计量额，可精确算 VWAP 均价，极少发生 EOF）。
func (c *Client) fetchTencentIntraday(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, []IntradayPoint, error) {
	mkt := stock.Market
	if mkt == "" {
		mkt = MarketPrefix(stock.Code)
	}
	sym := mkt + stock.Code
	endpoint := "https://web.ifzq.gtimg.cn/appstock/app/minute/query?code=" + sym
	raw, err := c.observedGet(ctx, "tencent", "intraday", stock.Code, endpoint)
	if err != nil {
		return nil, nil, err
	}
	var resp struct {
		Code int                        `json:"code"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Code != 0 {
		return nil, nil, errors.New("腾讯分时响应无效")
	}
	stockRaw, ok := resp.Data[sym]
	if !ok {
		return nil, nil, errors.New("腾讯分时缺少对应标的")
	}
	var entry struct {
		Data struct {
			Data []string `json:"data"`
			Date string   `json:"date"`
		} `json:"data"`
		QT map[string][]any `json:"qt"`
	}
	if err := json.Unmarshal(stockRaw, &entry); err != nil || len(entry.Data.Data) == 0 {
		return nil, nil, errors.New("腾讯分时序列为空")
	}
	if prevClose <= 0 {
		if qtRow, ok := entry.QT[sym]; ok && len(qtRow) > 4 {
			prevClose = anyToFloat(qtRow[4])
		}
	}
	if prevClose <= 0 {
		return nil, nil, errors.New("腾讯分时缺少昨收价")
	}

	points := make([]IntradayPoint, 0, len(entry.Data.Data))
	var prevCumVol, prevCumAmt float64
	for _, row := range entry.Data.Data {
		fields := strings.Fields(row)
		if len(fields) < 4 {
			continue
		}
		hhmm := fields[0]
		if len(hhmm) == 4 {
			hhmm = hhmm[:2] + ":" + hhmm[2:]
		}
		price := parseFloat(fields[1])
		cumVol := parseFloat(fields[2]) // 累计成交量（手）
		cumAmt := parseFloat(fields[3]) // 累计成交额（元）
		if price <= 0 {
			continue
		}
		avgP := price
		if cumVol > 0 && cumAmt > 0 {
			avgP = cumAmt / (cumVol * 100)
		}
		minVol := max(0, cumVol-prevCumVol)
		minAmt := max(0, cumAmt-prevCumAmt)
		prevCumVol = cumVol
		prevCumAmt = cumAmt
		points = append(points, IntradayPoint{
			Minute:   hhmm,
			Price:    price,
			AvgPrice: round2(avgP),
			Volume:   minVol,
			Amount:   minAmt,
			PctChg:   round2((price - prevClose) / prevClose * 100),
		})
	}
	if len(points) == 0 {
		return nil, nil, errors.New("腾讯分时无有效价格点")
	}
	summary := SummarizeIntradayPoints(stock, points, prevClose, openPct)
	if summary != nil {
		summary.TradeDate = parseCompactDate(entry.Data.Date)
	}
	return summary, points, nil
}

// fetchEMIntraday 作为分时备源从东方财富拉取当日分钟级分时序列。
func (c *Client) fetchEMIntraday(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, []IntradayPoint, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2his.eastmoney.com/api/qt/stock/trends2/get?secid=%s&fields1=f1,f2,f3,f4,f5,f6,f7,f8&fields2=f51,f52,f53,f54,f55,f56,f57,f58&ndays=1", secid)
	raw, err := c.observedGet(ctx, "eastmoney", "intraday", stock.Code, endpoint)
	if err != nil {
		return nil, nil, err
	}
	var resp struct {
		Data *struct {
			PreClose float64  `json:"preClose"`
			Trends   []string `json:"trends"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil || len(resp.Data.Trends) == 0 {
		return nil, nil, errors.New("当日分时数据为空")
	}
	if prevClose <= 0 {
		prevClose = resp.Data.PreClose
	}
	if prevClose <= 0 {
		return nil, nil, errors.New("缺少昨收参考价")
	}
	points := make([]IntradayPoint, 0, len(resp.Data.Trends))
	var tradeDate string
	for _, row := range resp.Data.Trends {
		parts := strings.Split(row, ",")
		if len(parts) < 3 {
			continue
		}
		price := parseFloat(parts[2])
		if price <= 0 {
			continue
		}
		stamp := parts[0]
		if len(stamp) >= 16 {
			day := stamp[:10]
			if tradeDate != "" && tradeDate != day {
				return nil, nil, errors.New("东财分时响应包含多个交易日")
			}
			tradeDate = day
		}
		var vol, amt, avgP float64
		if len(parts) >= 8 {
			vol = parseFloat(parts[5])
			amt = parseFloat(parts[6])
			avgP = parseFloat(parts[7])
		}
		if avgP <= 0 {
			avgP = price
		}
		points = append(points, IntradayPoint{
			Minute:   shortClock(parts[0]),
			Price:    price,
			AvgPrice: round2(avgP),
			Volume:   vol,
			Amount:   amt,
			PctChg:   round2((price - prevClose) / prevClose * 100),
		})
	}
	if len(points) == 0 {
		return nil, nil, errors.New("无有效分时价格")
	}
	summary := SummarizeIntradayPoints(stock, points, prevClose, openPct)
	if summary != nil {
		summary.TradeDate = tradeDate
	}
	return summary, points, nil
}

// SummarizeIntradayPoints 根据标准分钟分时序列计算涨停触及、炸板回撤、VWAP 偏离与早午盘强弱摘要（同时供 DuckDB 缓存复用）。
func SummarizeIntradayPoints(stock StockInfo, points []IntradayPoint, prevClose, openPct float64) *IntradaySummary {
	if len(points) == 0 {
		return nil
	}
	if prevClose <= 0 && points[0].Price > 0 {
		prevClose = points[0].Price / (1 + points[0].PctChg/100)
	}
	limitPct := 10.0
	if strings.Contains(strings.ToUpper(stock.Name), "ST") {
		limitPct = 5.0
	} else if strings.HasPrefix(stock.Code, "30") || strings.HasPrefix(stock.Code, "68") {
		limitPct = 20.0
	} else if stock.Market == "bj" {
		limitPct = 30.0
	}

	var highPrice, lowPrice, lastPrice, lastAvgPrice, morningClose float64
	var highTime, lowTime string
	lowPrice = math.MaxFloat64
	for _, pt := range points {
		if pt.Price <= 0 {
			continue
		}
		if pt.Price > highPrice {
			highPrice = pt.Price
			highTime = pt.Minute
		}
		if pt.Price < lowPrice {
			lowPrice = pt.Price
			lowTime = pt.Minute
		}
		if pt.Minute == "11:30" {
			morningClose = pt.Price
		}
		lastPrice = pt.Price
		if pt.AvgPrice > 0 {
			lastAvgPrice = pt.AvgPrice
		} else {
			lastAvgPrice = pt.Price
		}
	}
	if lastPrice <= 0 || prevClose <= 0 {
		return nil
	}
	if openPct == 0 && points[0].Price > 0 {
		openPct = round2((points[0].Price - prevClose) / prevClose * 100)
	}
	highPct := round2((highPrice - prevClose) / prevClose * 100)
	lowPct := round2((lowPrice - prevClose) / prevClose * 100)
	lastPct := round2((lastPrice - prevClose) / prevClose * 100)
	hitLimit := highPct >= limitPct-0.25
	brokenLimit := hitLimit && lastPct < limitPct-0.35
	pullback := round2(highPct - lastPct)
	rebound := round2(lastPct - lowPct)
	aboveVWAP := 0.0
	if lastAvgPrice > 0 {
		aboveVWAP = round2((lastPrice - lastAvgPrice) / lastAvgPrice * 100)
	}

	var desc []string
	desc = append(desc, fmt.Sprintf("开盘 %+.2f%%", openPct))
	desc = append(desc, fmt.Sprintf("日内最高 %+.2f%%（%s）、最低 %+.2f%%（%s）", highPct, highTime, lowPct, lowTime))
	if lastAvgPrice > 0 {
		desc = append(desc, fmt.Sprintf("较分时均价 %+.2f%%", aboveVWAP))
	}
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
		PointsCount:         len(points),
		LimitUpPct:          limitPct,
		HitLimitUp:          hitLimit,
		BrokenLimitUp:       brokenLimit,
		PullbackFromHighPct: pullback,
		ReboundFromLowPct:   rebound,
		VWAP:                round2(lastAvgPrice),
		AboveVWAPPct:        aboveVWAP,
		Summary:             strings.Join(desc, "；"),
	}
}

// fetchConcepts 拉取个股所属行业与概念板块涨跌，并过滤融资融券等非题材干扰标签。
func (c *Client) fetchConcepts(ctx context.Context, stock StockInfo) ([]SectorQuote, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/slist/get?spt=3&pi=0&pz=10&po=1&np=1&fields=f12,f14,f3&secid=%s", secid)
	raw, err := c.observedGet(ctx, "eastmoney", "stock_concepts", stock.Code, endpoint)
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

// fetchMarketBreadth 优先从同花顺扶摇拉取官方涨停统计，未启用或失败时回退东方财富涨停/炸板/跌停池并短周期缓存。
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

	if c.HasFuyao() {
		if bundle, err := c.fuyaoFetchTopicPools(ctx, tradeDate, indices); err == nil && bundle.Breadth != nil {
			c.mu.Lock()
			c.breadCache[dateCompact] = cachedBreadth{breadth: bundle.Breadth, expiresAt: now.Add(60 * time.Second)}
			c.mu.Unlock()
			return bundle.Breadth, nil
		}
	}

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
		raw, err := c.observedGet(ctx, "eastmoney", "zt_pool", dateCompact, ztURL)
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
		raw, err := c.observedGet(ctx, "eastmoney", "zb_pool", dateCompact, zbURL)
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
		raw, err := c.observedGet(ctx, "eastmoney", "dt_pool", dateCompact, dtURL)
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
	if c.HasFuyao() {
		if items, err := c.fuyaoFetchDragonTiger(ctx, code); err == nil {
			return items, nil
		}
	}
	filter := url.QueryEscape(fmt.Sprintf(`(SECURITY_CODE="%s")`, code))
	endpoint := "https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_DAILYBILLBOARD_DETAILSNEW&columns=SECURITY_CODE,TRADE_DATE,EXPLANATION,BILLBOARD_NET_AMT,BILLBOARD_BUY_AMT&pageNumber=1&pageSize=3&sortColumns=TRADE_DATE&sortTypes=-1&filter=" + filter
	raw, err := c.observedGet(ctx, "eastmoney", "dragon_tiger", code, endpoint)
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
	if c.HasFuyao() {
		if items, err := c.fuyaoFetchNews(ctx, stock); err == nil && len(items) > 0 {
			return items, nil
		}
	}
	var (
		wg   sync.WaitGroup
		anns []NewsItem
		cms  []NewsItem
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		endpoint := fmt.Sprintf("https://np-anotice-stock.eastmoney.com/api/security/ann?sr=-1&page_size=4&page_index=1&ann_type=A&stock_list=%s", stock.Code)
		raw, err := c.observedGet(ctx, "eastmoney", "stock_notices", stock.Code, endpoint)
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
		raw, err := c.observedGet(ctx, "eastmoney", "stock_news", kw, endpoint)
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
