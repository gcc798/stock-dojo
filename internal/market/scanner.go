package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/utils"
)

// 全市场扫描、批量报价与板块排行的单次拉取容量限制常量。
const (
	batchQuoteChunkSize = 50 // 单次批量报价接口最多合并的股票数量
	defaultPoolPageSize = 80 // 涨停/炸板/强势池单次拉取上限
)

// TopicPoolBundle 聚合当日全市场情绪统计以及涨停、炸板、强势股完整名单，供看板初筛复用。
type TopicPoolBundle struct {
	Breadth       *MarketBreadth // 全市场涨停/炸板/跌停情绪统计
	LimitUpStocks []PoolStock    // 当日涨停池完整标的列表
	BrokenStocks  []PoolStock    // 当日炸板池标的列表
	StrongStocks  []PoolStock    // 当日强势股/近期连板活跃池标的列表
}

// FetchIndicesWithDate 优先通过同花顺扶摇（若已配置），否则通过腾讯接口拉取四大宽基指数及交易所权威最新交易日（YYYY-MM-DD）。
func (c *Client) FetchIndicesWithDate(ctx context.Context) ([]IndexQuote, string, error) {
	if c.HasFuyao() {
		if list, tradeDate, err := c.fuyaoFetchIndices(ctx); err == nil && len(list) > 0 {
			return list, tradeDate, nil
		}
	}
	return c.FetchTencentIndicesQuick(ctx)
}

// FetchTencentIndicesQuick 直接走腾讯免费极速接口拉取四大宽基指数（0 扶摇配额消耗，供 5s/10s 高频跳动刷新复用）。
func (c *Client) FetchTencentIndicesQuick(ctx context.Context) ([]IndexQuote, string, error) {
	endpoint := "https://qt.gtimg.cn/q=sh000001,sz399001,sz399006,sh000688"
	raw, err := c.observedGet(ctx, "tencent", "indices", "4_indices", endpoint)
	if err != nil {
		return nil, "", err
	}
	indexNames := map[string]string{
		"sh000001": "上证指数",
		"sz399001": "深证成指",
		"sz399006": "创业板指",
		"sh000688": "科创50",
	}
	order := []string{"sh000001", "sz399001", "sz399006", "sh000688"}
	parsed := map[string]IndexQuote{}
	tradeDate := ""
	for _, line := range strings.Split(string(raw), ";") {
		line = strings.TrimSpace(line)
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimPrefix(strings.TrimSpace(line[:eq]), "v_")
		name, ok := indexNames[key]
		if !ok {
			continue
		}
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"`)
		fields := strings.Split(val, "~")
		if len(fields) < 40 {
			continue
		}
		price := parseFloat(fields[3])
		if price <= 0 {
			continue
		}
		if tradeDate == "" && len(fields[30]) >= 8 {
			if d := parseCompactDate(fields[30][:8]); d != "" {
				tradeDate = d
			}
		}
		parsed[key] = IndexQuote{
			Code:     key[2:],
			Name:     name,
			Price:    round2(price),
			PctChg:   round2(parseFloat(fields[32])),
			AmountYi: round2(parseFloat(fields[37]) / 10000),
		}
	}
	indices := make([]IndexQuote, 0, len(order))
	for _, k := range order {
		if item, ok := parsed[k]; ok {
			indices = append(indices, item)
		}
	}
	if len(indices) == 0 {
		return nil, "", errors.New("未解析到有效大盘指数")
	}
	return indices, tradeDate, nil
}

// FetchIndices 单次请求拉取上证、深证、创业板、科创 50 四大宽基指数实时行情。
func (c *Client) FetchIndices(ctx context.Context) ([]IndexQuote, error) {
	indices, _, err := c.FetchIndicesWithDate(ctx)
	return indices, err
}

func parseCompactDate(yyyymmdd string) string {
	if len(yyyymmdd) != 8 {
		return ""
	}
	if _, err := strconv.Atoi(yyyymmdd); err != nil {
		return ""
	}
	if _, err := time.Parse("20060102", yyyymmdd); err != nil {
		return ""
	}
	return yyyymmdd[:4] + "-" + yyyymmdd[4:6] + "-" + yyyymmdd[6:8]
}

// FetchBatchQuotes 单次（或分片）批量拉取多只 A 股实时报价与资金指标；东财异常时自动切腾讯备源。
func (c *Client) FetchBatchQuotes(ctx context.Context, codes []string) (map[string]PoolStock, error) {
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
	if len(cleaned) == 0 {
		return map[string]PoolStock{}, nil
	}

	chunks := make([][]string, 0, (len(cleaned)+batchQuoteChunkSize-1)/batchQuoteChunkSize)
	for i := 0; i < len(cleaned); i += batchQuoteChunkSize {
		end := min(i+batchQuoteChunkSize, len(cleaned))
		chunks = append(chunks, cleaned[i:end])
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "batch_quotes", Workers: min(4, len(chunks)), Quiet: len(chunks) == 1},
		chunks,
		func(chunk []string, idx int) string { return fmt.Sprintf("chunk_%d(%d)", idx, len(chunk)) },
		func(taskCtx context.Context, chunk []string) ([]PoolStock, error) {
			// 已配置扶摇时直接走「扶摇官方快照 + 腾讯批量换手/量比/估值」并行互补，彻底避开东财 push2 EOF 拦截。
			if c.HasFuyao() {
				var (
					wg   sync.WaitGroup
					fMap map[string]PoolStock
					fErr error
					tLst []PoolStock
					tErr error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					fMap, fErr = c.fuyaoFetchBatchQuotes(taskCtx, chunk)
				}()
				go func() {
					defer wg.Done()
					tLst, tErr = c.fetchTencentBatchQuotes(taskCtx, chunk)
				}()
				wg.Wait()

				if fErr == nil && len(fMap) > 0 {
					tByCode := make(map[string]PoolStock, len(tLst))
					for _, item := range tLst {
						tByCode[item.Code] = item
					}
					out := make([]PoolStock, 0, len(fMap))
					for code, st := range fMap {
						if tq, ok := tByCode[code]; ok {
							if st.Turnover == 0 {
								st.Turnover = tq.Turnover
							}
							if st.VolumeRatio == 0 {
								st.VolumeRatio = tq.VolumeRatio
							}
							if st.PE == 0 {
								st.PE = tq.PE
							}
							if st.MarketCapYi == 0 {
								st.MarketCapYi = tq.MarketCapYi
							}
						}
						out = append(out, st)
					}
					return out, nil
				}
				if tErr == nil && len(tLst) > 0 {
					return tLst, nil
				}
			}

			emList, emErr := c.fetchEMBatchQuotes(taskCtx, chunk)
			if emErr == nil && len(emList) > 0 {
				return emList, nil
			}
			tList, tErr := c.fetchTencentBatchQuotes(taskCtx, chunk)
			if tErr == nil && len(tList) > 0 {
				c.metrics.Observe(taskCtx, utils.CallObservation{
					Provider: "tencent",
					Endpoint: "batch_quote",
					Target:   fmt.Sprintf("batch=%d", len(chunk)),
					Fallback: true,
				})
				return tList, nil
			}
			return nil, fmt.Errorf("批量报价失败(东财: %v; 腾讯: %v)", emErr, tErr)
		},
	)

	out := make(map[string]PoolStock, len(cleaned))
	var firstErr error
	for _, r := range results {
		if r.Err != nil {
			if firstErr == nil {
				firstErr = r.Err
			}
			continue
		}
		for _, item := range r.Value {
			out[item.Code] = item
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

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

func (c *Client) fetchEMBatchQuotes(ctx context.Context, codes []string) ([]PoolStock, error) {
	secids := make([]string, 0, len(codes))
	for _, code := range codes {
		secids = append(secids, EastMoneySecID(code, MarketPrefix(code)))
	}
	endpoint := "https://push2.eastmoney.com/api/qt/ulist.np/get?fltt=2&invt=2&fields=f2,f3,f6,f8,f9,f10,f12,f13,f14,f15,f16,f17,f18,f21,f62,f100&secids=" + strings.Join(secids, ",")
	raw, err := c.observedGet(ctx, "eastmoney", "batch_quote", fmt.Sprintf("batch=%d", len(codes)), endpoint)
	if err != nil {
		return nil, err
	}
	return parseEMQuoteDiff(raw)
}

func (c *Client) fetchTencentBatchQuotes(ctx context.Context, codes []string) ([]PoolStock, error) {
	syms := make([]string, 0, len(codes))
	for _, code := range codes {
		syms = append(syms, MarketPrefix(code)+code)
	}
	endpoint := "https://qt.gtimg.cn/q=" + strings.Join(syms, ",")
	raw, err := c.observedGet(ctx, "tencent", "batch_quote", fmt.Sprintf("batch=%d", len(codes)), endpoint)
	if err != nil {
		return nil, err
	}
	var out []PoolStock
	for _, line := range strings.Split(string(raw), ";") {
		line = strings.TrimSpace(line)
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimPrefix(strings.TrimSpace(line[:eq]), "v_")
		if len(key) < 8 {
			continue
		}
		mkt := key[:2]
		code := key[2:]
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"`)
		fields := strings.Split(val, "~")
		if len(fields) < 46 {
			continue
		}
		price := parseFloat(fields[3])
		if price <= 0 {
			continue
		}
		prev := parseFloat(fields[4])
		open := parseFloat(fields[5])
		openPct := 0.0
		if prev > 0 && open > 0 {
			openPct = round2((open - prev) / prev * 100)
		}
		volRatio := 0.0
		if len(fields) > 49 {
			volRatio = parseFloat(fields[49])
		}
		// 腾讯行情响应为 GBK 编码，非合法 UTF-8 名称直接置空，由本地码表/自选库提供准确中文简称避免乱码。
		name := strings.TrimSpace(fields[1])
		if !utf8.ValidString(name) || strings.ContainsRune(name, '\uFFFD') {
			name = ""
		}
		out = append(out, PoolStock{
			Code:        code,
			Market:      mkt,
			Name:        name,
			Price:       price,
			PrevClose:   prev,
			Open:        open,
			High:        parseFloat(fields[33]),
			Low:         parseFloat(fields[34]),
			PctChg:      round2(parseFloat(fields[32])),
			OpenPct:     openPct,
			Turnover:    round2(parseFloat(fields[38])),
			VolumeRatio: round2(volRatio),
			AmountYi:    round2(parseFloat(fields[37]) / 10000),
			PE:          round2(parseFloat(fields[39])),
			MarketCapYi: round2(parseFloat(fields[44])),
		})
	}
	return out, nil
}

// FetchTopicPools 优先调用同花顺扶摇官方涨停/炸板/跌停与统计接口（含涨停原因与权威封板率），不可用时自动降级东财公开专题池。
func (c *Client) FetchTopicPools(ctx context.Context, tradeDate string, indices []IndexQuote) (*TopicPoolBundle, error) {
	if c.HasFuyao() {
		if bundle, err := c.fuyaoFetchTopicPools(ctx, tradeDate, indices); err == nil && bundle != nil && bundle.Breadth != nil {
			return bundle, nil
		}
	}
	dateCompact := strings.ReplaceAll(tradeDate, "-", "")
	type poolTask struct {
		name string
		url  string
	}
	tasks := []poolTask{
		{
			name: "zt_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=%d&sort=lbc:desc&date=%s", defaultPoolPageSize, dateCompact),
		},
		{
			name: "zb_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZBPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=50&sort=zbc:desc&date=%s", dateCompact),
		},
		{
			name: "dt_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicDTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=20&sort=fund:asc&date=%s", dateCompact),
		},
		{
			name: "strong_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicQSPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=60&sort=zdp:desc&date=%s", dateCompact),
		},
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "market_topic_pools", Workers: 4, Quiet: true},
		tasks,
		func(t poolTask, _ int) string { return t.name },
		func(taskCtx context.Context, t poolTask) ([]byte, error) {
			return c.observedGet(taskCtx, "eastmoney", t.name, dateCompact, t.url)
		},
	)

	var (
		ztCount, zbCount, dtCount, maxLBC int
		leaders                           []string
		ztStocks, zbStocks, strongStocks  []PoolStock
		ztLoaded                          bool
	)

	// 1：解析涨停池与连板高度梯队（显式记录解析失败日志，避免静默显示 0 家）。
	if results[0].Err == nil {
		var resp struct {
			Data *struct {
				TC   int            `json:"tc"`
				Pool []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if err := json.Unmarshal(results[0].Value, &resp); err != nil {
			slog.Warn("解析东财涨停池 JSON 失败", "req_id", utils.RequestID(ctx), "date", dateCompact, "error", err)
		} else if resp.Data != nil {
			ztLoaded = true
			ztCount = resp.Data.TC
			for _, p := range resp.Data.Pool {
				lbc := anyToInt(p.LBC)
				if lbc > maxLBC {
					maxLBC = lbc
				}
				if len(leaders) < 4 && lbc >= 2 {
					label := fmt.Sprintf("%s(%d板", strings.TrimSpace(p.Name), lbc)
					if hy := strings.TrimSpace(p.HYBK); hy != "" {
						label += "/" + hy
					}
					leaders = append(leaders, label+")")
				}
				st := p.toPoolStock("zt_pool", true, false)
				if st.Code != "" {
					ztStocks = append(ztStocks, st)
				}
			}
		}
	}

	// 2：解析炸板池。
	if results[1].Err == nil {
		var resp struct {
			Data *struct {
				TC   int            `json:"tc"`
				Pool []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if err := json.Unmarshal(results[1].Value, &resp); err != nil {
			slog.Warn("解析东财炸板池 JSON 失败", "req_id", utils.RequestID(ctx), "date", dateCompact, "error", err)
		} else if resp.Data != nil {
			zbCount = resp.Data.TC
			for _, p := range resp.Data.Pool {
				st := p.toPoolStock("zb_pool", false, true)
				if st.Code != "" {
					zbStocks = append(zbStocks, st)
				}
			}
		}
	}

	// 3：解析跌停家数。
	if results[2].Err == nil {
		var resp struct {
			Data *struct {
				TC int `json:"tc"`
			} `json:"data"`
		}
		if json.Unmarshal(results[2].Value, &resp) == nil && resp.Data != nil {
			dtCount = resp.Data.TC
		}
	}

	// 4：解析强势股/近期活跃池（用于捕捉断板反包、高辨识度核心和昨日涨停延续）。
	if results[3].Err == nil {
		var resp struct {
			Data *struct {
				Pool []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if json.Unmarshal(results[3].Value, &resp) == nil && resp.Data != nil {
			for _, p := range resp.Data.Pool {
				st := p.toPoolStock("strong_pool", false, false)
				st.YesterdayLimitUp = true
				if st.Code != "" {
					strongStocks = append(strongStocks, st)
				}
			}
		}
	}

	if !ztLoaded && len(zbStocks) == 0 && len(strongStocks) == 0 {
		return nil, errors.New("全市场涨停与强势情绪池暂不可用")
	}
	var breadth *MarketBreadth
	// 仅当涨停池实际拉取成功时才构造全市场情绪统计，避免接口失败时误显示“涨停 0 家 / 情绪冰点”。
	if ztLoaded {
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
		breadth = &MarketBreadth{
			TradeDate:        tradeDate,
			LimitUpCount:     ztCount,
			BrokenBoardCount: zbCount,
			LimitDownCount:   dtCount,
			BrokenRatePct:    brokenRate,
			MaxConsecutive:   maxLBC,
			HighLeaders:      leaders,
			TotalAmountYi:    round2(totalYi),
		}
	}
	return &TopicPoolBundle{
		Breadth:       breadth,
		LimitUpStocks: ztStocks,
		BrokenStocks:  zbStocks,
		StrongStocks:  strongStocks,
	}, nil
}

// emTopicEntry 兼容东财专题池（涨停/炸板/强势池）字段在数字与字符串间漂移的实际响应格式（如 fbt 既可能是 93512 也可能是 "093512"）。
type emTopicEntry struct {
	Code          string `json:"c"`
	Market        any    `json:"m"`
	Name          string `json:"n"`
	PriceMilli    any    `json:"p"`
	PctChg        any    `json:"zdp"`
	Amount        any    `json:"amount"`
	FloatCap      any    `json:"ltsz"`
	TurnoverRatio any    `json:"turnoverratio"`
	TurnoverHS    any    `json:"hs"`
	SealFund      any    `json:"fund"`
	FirstSealTime any    `json:"fbt"`
	LBC           any    `json:"lbc"`
	ZBC           any    `json:"zbc"`
	HYBK          string `json:"hybk"`
}

func (p emTopicEntry) toPoolStock(source string, isLimitUp, isBroken bool) PoolStock {
	code := ExtractCode(p.Code)
	if code == "" {
		return PoolStock{}
	}
	mktCode := anyToInt(p.Market)
	mkt := MarketPrefix(code)
	if mktCode == 1 {
		mkt = "sh"
	} else if mktCode == 0 && (strings.HasPrefix(code, "0") || strings.HasPrefix(code, "3")) {
		mkt = "sz"
	}
	turnover := anyToFloat(p.TurnoverRatio)
	if turnover == 0 {
		turnover = anyToFloat(p.TurnoverHS)
	}
	price := round2(anyToFloat(p.PriceMilli) / 1000)
	pctChg := anyToFloat(p.PctChg)
	prevClose := 0.0
	if price > 0 && pctChg > -99 {
		prevClose = round2(price / (1 + pctChg/100))
	}
	return PoolStock{
		Code:              code,
		Market:            mkt,
		Name:              strings.TrimSpace(p.Name),
		Price:             price,
		PrevClose:         prevClose,
		PctChg:            round2(pctChg),
		Turnover:          round2(turnover),
		AmountYi:          round2(anyToFloat(p.Amount) / 1e8),
		MarketCapYi:       round2(anyToFloat(p.FloatCap) / 1e8),
		Industry:          strings.TrimSpace(p.HYBK),
		SectorName:        strings.TrimSpace(p.HYBK),
		ConsecutiveBoards: anyToInt(p.LBC),
		SealAmountYi:      round2(anyToFloat(p.SealFund) / 1e8),
		FirstSealTime:     formatCompactClock(anyToClockString(p.FirstSealTime)),
		BrokenCount:       anyToInt(p.ZBC),
		IsLimitUp:         isLimitUp,
		IsBrokenBoard:     isBroken,
		Sources:           []string{source},
	}
}

func anyToInt(v any) int {
	return int(anyToFloat(v))
}

func anyToClockString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x <= 0 {
			return ""
		}
		return fmt.Sprintf("%06d", int64(x))
	case int:
		if x <= 0 {
			return ""
		}
		return fmt.Sprintf("%06d", x)
	default:
		return ""
	}
}

func formatCompactClock(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == 5 {
		s = "0" + s
	}
	if len(s) == 6 {
		return s[:2] + ":" + s[2:4] + ":" + s[4:6]
	}
	return s
}

// FetchHotSectors 拉取当日领涨行业或概念板块排行（自动过滤融资融券、昨日连板等非主线干扰标签）。
func (c *Client) FetchHotSectors(ctx context.Context, kind string, limit int) ([]HotSector, error) {
	if limit <= 0 {
		limit = 8
	}
	fs := "m:90+t:2+f:!50"
	label := "industry"
	if kind == "concept" {
		fs = "m:90+t:3+f:!50"
		label = "concept"
	}
	fetchSize := min(limit*3, 40)
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f3&fs=%s&fields=f12,f14,f3,f62,f128,f140,f136", fetchSize, fs)
	raw, err := c.observedGet(ctx, "eastmoney", "hot_sectors_"+label, fmt.Sprintf("top=%d", limit), endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			Diff []struct {
				Code       string `json:"f12"`
				Name       string `json:"f14"`
				PctChg     any    `json:"f3"`
				MainFlow   any    `json:"f62"`
				LeaderName string `json:"f128"`
				LeaderCode string `json:"f140"`
				LeaderPct  any    `json:"f136"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil {
		return nil, errors.New("板块排行数据为空")
	}
	out := make([]HotSector, 0, limit)
	for _, item := range resp.Data.Diff {
		name := strings.TrimSpace(item.Name)
		if isNoiseSectorName(name) {
			continue
		}
		out = append(out, HotSector{
			Code:         item.Code,
			Name:         name,
			Kind:         label,
			PctChg:       round2(anyToFloat(item.PctChg)),
			MainFlowYi:   round2(anyToFloat(item.MainFlow) / 1e8),
			LeaderCode:   ExtractCode(item.LeaderCode),
			LeaderName:   strings.TrimSpace(item.LeaderName),
			LeaderPctChg: round2(anyToFloat(item.LeaderPct)),
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func isNoiseSectorName(name string) bool {
	if name == "" {
		return true
	}
	noise := []string{
		"昨日", "融资融券", "融券", "股通", "富时", "MSCI", "标准普尔",
		"百元股", "证金", "转债", "股权激励", "预盈", "预亏", "HS300",
		"上证", "深成", "中证", "创业板综", "破净", "高股息", "基金重仓",
		"机构重仓", "QFII", "社保重仓", "沪股通", "深股通", "ST股", "次新",
	}
	for _, kw := range noise {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return false
}

// FetchSectorTopStocks 拉取指定板块内按涨幅与资金活跃度排名的前排个股，用于捕捉主线前排与趋势低吸候选。
func (c *Client) FetchSectorTopStocks(ctx context.Context, sectorCode, sectorName string, limit int) ([]PoolStock, error) {
	if sectorCode == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 8
	}
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f3&fs=b:%s+f:!50&fields=f2,f3,f6,f8,f9,f10,f12,f13,f14,f15,f16,f17,f18,f21,f62,f100", limit, sectorCode)
	raw, err := c.observedGet(ctx, "eastmoney", "sector_stocks", sectorName, endpoint)
	if err != nil {
		return nil, err
	}
	list, err := parseEMQuoteDiff(raw)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].SectorName = sectorName
		list[i].Sources = []string{"hot_sectors"}
	}
	return list, nil
}

// FetchMarketRanking 拉取全市场多维度排行榜（amount_top / main_flow_top / momentum_top / turnover_top / value_top）。
func (c *Client) FetchMarketRanking(ctx context.Context, kind string, limit int) ([]PoolStock, error) {
	if limit <= 0 {
		limit = 40
	}
	fid := "f6"
	switch kind {
	case "main_flow_top":
		fid = "f62"
	case "momentum_top":
		fid = "f3"
	case "turnover_top":
		fid = "f8"
	case "value_top":
		fid = "f21"
	default:
		kind = "amount_top"
		fid = "f6"
	}
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=%s&fs=m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23&fields=f2,f3,f6,f8,f9,f10,f12,f13,f14,f15,f16,f17,f18,f21,f62,f100", limit, fid)
	raw, err := c.observedGet(ctx, "eastmoney", "ranking_"+kind, fmt.Sprintf("top=%d", limit), endpoint)
	if err != nil {
		return nil, err
	}
	list, err := parseEMQuoteDiff(raw)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Sources = []string{kind}
	}
	return list, nil
}

// FetchDailyBarsCached 优先 0ms 读本地 SQLite 收盘日 K 缓存，仅对缺少足够历史数据的股票通过网络补齐。
func (c *Client) FetchDailyBarsCached(ctx context.Context, stock StockInfo, store RegistryStore, todayStr string, isClosed bool) ([]DailyBar, bool, error) {
	if store != nil {
		cached, err := store.GetRecentBars(ctx, stock.Code, defaultRecentBarDays)
		if err == nil && len(cached) >= minCachedBarThreshold {
			lastDate := cached[len(cached)-1].TradeDate
			// 盘中只要本地缓存已覆盖昨日或更近收盘日，则直接零网络返回，今日数据由实时行情拼装。
			if !isClosed && lastDate >= previousWeekdayDate(todayStr) {
				c.metrics.Observe(ctx, utils.CallObservation{
					Provider: "sqlite",
					Endpoint: "daily_kline_cache",
					Target:   stock.Code,
					Cached:   true,
				})
				return cached, true, nil
			}
			if isClosed && lastDate >= todayStr {
				c.metrics.Observe(ctx, utils.CallObservation{
					Provider: "sqlite",
					Endpoint: "daily_kline_cache",
					Target:   stock.Code,
					Cached:   true,
				})
				return cached, true, nil
			}
		}
	}
	bars, err := c.fetchDailyBars(ctx, stock, store, todayStr, isClosed)
	return bars, false, err
}

// FetchAuxContext 为大师深度研判并发补拉单只股票的近期龙虎榜与公告资讯（允许部分缺失）。
func (c *Client) FetchAuxContext(ctx context.Context, stock StockInfo) ([]DragonTigerItem, []NewsItem) {
	type auxItem struct {
		lhb  []DragonTigerItem
		news []NewsItem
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

// ResolveStockQuick 优先查询本地码表，未命中则经东财公开建议接口核验并自动落库，供自选股录入复用。
func (c *Client) ResolveStockQuick(ctx context.Context, query string, store RegistryStore) (StockInfo, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return StockInfo{}, errors.New("请输入 6 位股票代码或股票简称")
	}
	if store != nil {
		if code := ExtractCode(query); code != "" {
			if info, err := store.GetStock(ctx, code); err == nil && info.Name != "" {
				return info, nil
			}
		}
		if info, err := store.FindStockByNameOrAlias(ctx, query); err == nil && info.Code != "" {
			return info, nil
		}
	}
	hits, err := c.SearchStock(ctx, query)
	if err != nil {
		return StockInfo{}, fmt.Errorf("查询公开股票码表失败: %w", err)
	}
	if len(hits) == 0 {
		return StockInfo{}, fmt.Errorf("未找到与 %q 匹配的 A 股标的", query)
	}
	picked := hits[0]
	for _, h := range hits {
		if h.Code == query || h.Name == query {
			picked = h
			break
		}
	}
	if store != nil {
		if query != picked.Code && query != picked.Name && len([]rune(query)) >= 2 && len([]rune(query)) <= 12 {
			picked.Aliases = []string{query}
		}
		if err := store.UpsertStock(ctx, picked); err != nil {
			slog.Warn("自选录入回写本地码表失败", "code", picked.Code, "error", err)
		}
	}
	return picked, nil
}

func parseEMQuoteDiff(raw []byte) ([]PoolStock, error) {
	var resp struct {
		Data *struct {
			Diff []struct {
				Price       any    `json:"f2"`
				PctChg      any    `json:"f3"`
				Amount      any    `json:"f6"`
				Turnover    any    `json:"f8"`
				PE          any    `json:"f9"`
				VolumeRatio any    `json:"f10"`
				Code        string `json:"f12"`
				MarketCode  int    `json:"f13"`
				Name        string `json:"f14"`
				High        any    `json:"f15"`
				Low         any    `json:"f16"`
				Open        any    `json:"f17"`
				PrevClose   any    `json:"f18"`
				FloatCap    any    `json:"f21"`
				MainFlow    any    `json:"f62"`
				Industry    string `json:"f100"`
			} `json:"diff"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil {
		return nil, errors.New("东财列表行情响应为空")
	}
	out := make([]PoolStock, 0, len(resp.Data.Diff))
	for _, d := range resp.Data.Diff {
		code := ExtractCode(d.Code)
		if code == "" {
			continue
		}
		price := anyToFloat(d.Price)
		if price <= 0 {
			continue
		}
		mkt := MarketPrefix(code)
		if d.MarketCode == 1 {
			mkt = "sh"
		} else if d.MarketCode == 0 && (strings.HasPrefix(code, "0") || strings.HasPrefix(code, "3")) {
			mkt = "sz"
		}
		prev := anyToFloat(d.PrevClose)
		open := anyToFloat(d.Open)
		openPct := 0.0
		if prev > 0 && open > 0 {
			openPct = round2((open - prev) / prev * 100)
		}
		ind := strings.TrimSpace(d.Industry)
		if ind == "-" {
			ind = ""
		}
		out = append(out, PoolStock{
			Code:        code,
			Market:      mkt,
			Name:        strings.TrimSpace(d.Name),
			Price:       round2(price),
			PrevClose:   round2(prev),
			Open:        round2(open),
			High:        round2(anyToFloat(d.High)),
			Low:         round2(anyToFloat(d.Low)),
			PctChg:      round2(anyToFloat(d.PctChg)),
			OpenPct:     openPct,
			Turnover:    round2(anyToFloat(d.Turnover)),
			VolumeRatio: round2(anyToFloat(d.VolumeRatio)),
			AmountYi:    round2(anyToFloat(d.Amount) / 1e8),
			MarketCapYi: round2(anyToFloat(d.FloatCap) / 1e8),
			PE:          round2(anyToFloat(d.PE)),
			MainFlowWan: round2(anyToFloat(d.MainFlow) / 1e4),
			Industry:    ind,
			SectorName:  ind,
		})
	}
	return out, nil
}

func anyToFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		if x == "-" || x == "" {
			return 0
		}
		return parseFloat(x)
	default:
		return 0
	}
}

func previousWeekdayDate(todayStr string) string {
	t, err := time.Parse("2006-01-02", todayStr)
	if err != nil {
		return todayStr
	}
	for range 4 {
		t = t.AddDate(0, 0, -1)
		if t.Weekday() != time.Saturday && t.Weekday() != time.Sunday {
			return t.Format("2006-01-02")
		}
	}
	return t.Format("2006-01-02")
}

// FetchTopicPoolsByDate 并行查询指定交易日的完整涨停池和炸板池，任一名单失败则返回错误。
func (c *Client) FetchTopicPoolsByDate(ctx context.Context, date string) (*TopicPoolBundle, error) {
	results, _ := utils.RunBatch(ctx, utils.BatchOptions{Name: "dated_topic_pools", Workers: 2, Quiet: true, FailFast: true},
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
		c.metrics.Observe(ctx, utils.CallObservation{Provider: "market", Endpoint: kind + "_pool", Target: date, Cached: true})
		return cached.items, nil
	}

	var items []PoolStock
	var loaded bool
	if c.HasFuyao() {
		items, err = c.fuyaoDatedTopicPool(ctx, day, kind)
		loaded = err == nil
	}
	if !loaded || (kind == "zt" && len(items) == 0) {
		fallback, fallbackErr := c.fetchEMDatedTopicPool(ctx, day, kind)
		if fallbackErr == nil {
			items = fallback
		} else if !loaded {
			// 上游错误正文可能含诊断数据；仅保留日期和池类型。
			return nil, fmt.Errorf("%s %s 名单暂不可用", date, kind)
		}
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

// fetchEMDatedTopicPool 按显式 date 查询东财备源，校验响应日期并取全分页。
func (c *Client) fetchEMDatedTopicPool(ctx context.Context, day time.Time, kind string) ([]PoolStock, error) {
	endpoint, sortBy := "getTopicZTPool", "lbc:desc"
	if kind == "zb" {
		endpoint, sortBy = "getTopicZBPool", "zbc:desc"
	}
	date := day.Format("20060102")
	return collectTopicPages(func(page int) ([]PoolStock, int, error) {
		endpointURL := fmt.Sprintf("https://push2ex.eastmoney.com/%s?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=%d&pagesize=100&sort=%s&date=%s",
			endpoint, page-1, sortBy, date)
		raw, err := c.observedGet(ctx, "eastmoney", kind+"_pool", date, endpointURL)
		if err != nil {
			return nil, 0, err
		}
		var response struct {
			Code *int `json:"rc"`
			Data *struct {
				Date  any            `json:"qdate"`
				Total *int           `json:"tc"`
				Pool  []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &response); err != nil || response.Code == nil || *response.Code != 0 {
			return nil, 0, errors.New("东财票池响应无效")
		}
		if response.Data == nil {
			return nil, 0, nil
		}
		data := response.Data
		if data.Total == nil || (*data.Total > 0 && strconv.Itoa(anyToInt(data.Date)) != date) {
			return nil, 0, errors.New("东财票池日期或总数不匹配")
		}
		items := make([]PoolStock, 0, len(data.Pool))
		for _, entry := range data.Pool {
			stock := entry.toPoolStock(kind, kind == "zt", kind == "zb")
			stock.Sources = []string{kind, "eastmoney"}
			items = append(items, stock)
		}
		return items, *data.Total, nil
	})
}
