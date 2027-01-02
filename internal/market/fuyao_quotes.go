package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// fuyaoSearchStock 调用同花顺官方标的检索接口，按代码或中文简称解析 A 股标的。
func (c *Client) fuyaoSearchStock(ctx context.Context, keyword string) ([]StockInfo, error) {
	path := "/api/meta/tickers/search?asset_type=a-share&limit=8&q=" + url.QueryEscape(keyword)
	raw, err := c.fuyaoGet(ctx, "ticker_search", keyword, path)
	if err != nil {
		return nil, err
	}
	var data struct {
		Item []struct {
			Ticker   string `json:"ticker"`   // 供应商原始证券代码
			Name     string `json:"name"`     // 对象名称或证券简称
			Exchange string `json:"exchange"` // 证券交易所编码
		} `json:"item"` // 当前端点返回的单项或数组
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
		Timestamp int64 `json:"timestamp"` // 上游提供的查询或报价批次时间戳
		Item      []struct {
			THSCode            string  `json:"thscode"`                // 同花顺证券或指数标准代码
			Ticker             string  `json:"ticker"`                 // 供应商原始证券代码
			LastPrice          float64 `json:"last_price"`             // 供应商返回的最新成交价格
			PriceChangeRatioPc float64 `json:"price_change_ratio_pct"` // 供应商返回的涨跌百分比
			Turnover           float64 `json:"turnover"`               // 成交额，单位元
		} `json:"item"` // 当前端点返回的单项或数组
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
		rawDate := time.UnixMilli(data.Timestamp).In(tz).Format("2006-01-02")
		tradeDate = c.CachedMarketClock(ShanghaiNow()).NormalizeTradeDate(rawDate)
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
		Timestamp int64 `json:"timestamp"` // 上游提供的查询或报价批次时间戳
		Item      []struct {
			Ticker             string  `json:"ticker"`                 // 供应商原始证券代码
			LastPrice          float64 `json:"last_price"`             // 供应商返回的最新成交价格
			PriceChangeRatioPc float64 `json:"price_change_ratio_pct"` // 供应商返回的涨跌百分比
			OpenPrice          float64 `json:"open_price"`             // 交易日或采样区间的开盘价
			HighPrice          float64 `json:"high_price"`             // 供应商返回的最高成交价格
			LowPrice           float64 `json:"low_price"`              // 供应商返回的最低成交价格
			PrevPrice          float64 `json:"prev_price"`             // 供应商记录的上一基准价
			Volume             float64 `json:"volume"`                 // 行情源记录的原始成交量
			Turnover           float64 `json:"turnover"`               // 成交额，单位元
		} `json:"item"` // 当前端点返回的单项或数组
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	clock := c.CachedMarketClock(ShanghaiNow())
	sourceAt := quoteUnix(data.Timestamp)
	calibratedDate := ""
	if !sourceAt.IsZero() {
		calibratedDate = clock.NormalizeTradeDate(sourceAt.In(clock.Now.Location()).Format(time.DateOnly))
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
			Code: code, QuoteSource: "fuyao", SourceAt: sourceAt, BatchTime: len(data.Item) > 1, TradeDate: calibratedDate,
			Market:    MarketPrefix(code),
			Price:     round2(it.LastPrice),
			PrevClose: round2(it.PrevPrice),
			Open:      round2(it.OpenPrice),
			High:      round2(it.HighPrice),
			Low:       round2(it.LowPrice),
			PctChg:    round2(it.PriceChangeRatioPc),
			OpenPct:   openPct,
			AmountYi:  round2(it.Turnover / 1e8),
			Volume:    it.Volume,
		}
	}
	return out, nil
}

// fuyaoDailySeries 保留上游返回的单个股票日 K 序列。
type fuyaoDailySeries struct {
	code string     // 归一化后的证券代码
	bars []DailyBar // 该证券按交易日排列的日K
}

// fuyaoHistoricalBars 解码单批前复权日 K，将成交量转换为本地统一的手数。
func (c *Client) fuyaoHistoricalBars(ctx context.Context, chunk []StockInfo, startMS, endMS int64) ([]fuyaoDailySeries, error) {
	thsList := make([]string, 0, len(chunk))
	for _, st := range chunk {
		if tc := FuyaoTHSCode(st.Code, st.Market); tc != "" {
			thsList = append(thsList, tc)
		}
	}
	path := fmt.Sprintf("/api/a-share/prices/historical-batch?thscodes=%s&interval=1d&start=%d&end=%d&adjust=forward",
		url.QueryEscape(strings.Join(thsList, ",")), startMS, endMS)
	raw, err := c.fuyaoGet(ctx, "historical_batch", fmt.Sprintf("batch=%d", len(thsList)), path)
	if err != nil {
		return nil, err
	}
	var data struct {
		Item []struct {
			THSCode string `json:"thscode"` // 同花顺证券或指数标准代码
			Bars    []struct {
				DateMS   int64   `json:"date_ms"`     // 上游时间戳，单位毫秒
				Open     float64 `json:"open_price"`  // 供应商返回的开盘成交价
				High     float64 `json:"high_price"`  // 交易日或采样区间内最高价
				Low      float64 `json:"low_price"`   // 交易日或采样区间内最低价
				Close    float64 `json:"close_price"` // 收盘价或供应商最近有效价格
				Volume   float64 `json:"volume"`      // 行情源记录的原始成交量
				Turnover float64 `json:"turnover"`    // 成交额，单位元
			} `json:"item"` // 供应商返回的日K序列
		} `json:"item"` // 当前端点返回的单项或数组
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	batchOut := make([]fuyaoDailySeries, 0, len(data.Item))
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
		batchOut = append(batchOut, fuyaoDailySeries{code: code, bars: bars})
	}
	return batchOut, nil
}
