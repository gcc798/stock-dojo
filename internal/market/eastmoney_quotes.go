package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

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
		} `json:"data"` // 接口的结构化业务数据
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

func (c *Client) fetchEMBatchQuotes(ctx context.Context, codes []string) ([]PoolStock, error) {
	secids := make([]string, 0, len(codes))
	for _, code := range codes {
		secids = append(secids, EastMoneySecID(code, MarketPrefix(code)))
	}
	endpoint := "https://push2.eastmoney.com/api/qt/ulist.np/get?fltt=2&invt=2&fields=f2,f3,f6,f8,f9,f10,f12,f13,f14,f15,f16,f17,f18,f21,f62,f100,f124&secids=" + strings.Join(secids, ",")
	raw, err := c.observedGet(ctx, "eastmoney", "batch_quote", fmt.Sprintf("batch=%d", len(codes)), endpoint)
	if err != nil {
		return nil, err
	}
	items, err := parseEMQuoteDiff(raw)
	for i := range items {
		items[i].QuoteSource = "eastmoney"
	}
	return items, err
}

func parseEMQuoteDiff(raw []byte) ([]PoolStock, error) {
	var resp struct {
		Data *struct {
			Diff []struct {
				Price       any    `json:"f2"`   // 标的价格，进入领域对象后以元表示
				PctChg      any    `json:"f3"`   // 相对昨收的涨跌百分比
				Amount      any    `json:"f6"`   // 上游成交额，进入领域对象前归一化单位
				Turnover    any    `json:"f8"`   // 行情换手指标
				PE          any    `json:"f9"`   // 供应商提供的市盈率
				VolumeRatio any    `json:"f10"`  // 当前成交量相对基准成交量的比例
				Code        string `json:"f12"`  // 对应的业务状态码或标的标识
				MarketCode  int    `json:"f13"`  // 供应商编号表示的交易所
				Name        string `json:"f14"`  // 对象名称或证券简称
				High        any    `json:"f15"`  // 交易日或采样区间内最高价
				Low         any    `json:"f16"`  // 交易日或采样区间内最低价
				Open        any    `json:"f17"`  // 供应商返回的开盘成交价
				PrevClose   any    `json:"f18"`  // 用于计算现价涨跌幅的昨收价
				FloatCap    any    `json:"f21"`  // 供应商返回的流通市值
				MainFlow    any    `json:"f62"`  // 供应商返回的主力流入金额
				Industry    string `json:"f100"` // 所属行业名称
				Timestamp   int64  `json:"f124"` // 上游提供的查询或报价批次时间戳
			} `json:"diff"` // 列表行情对应的记录集合
		} `json:"data"` // 接口的结构化业务数据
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
			SourceAt:    quoteUnix(d.Timestamp),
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

func (c *Client) fetchEMStockMatches(ctx context.Context, keyword string) ([]StockInfo, error) {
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
				Code       string `json:"Code"`       // 对应的业务状态码或标的标识
				Name       string `json:"Name"`       // 对象名称或证券简称
				Classify   string `json:"Classify"`   // 供应商的证券分类
				MarketType string `json:"MarketType"` // 供应商返回的市场分类
			} `json:"Data"` // 接口的结构化业务数据
		} `json:"QuotationCodeTable"` // 东财股票搜索返回的码表结果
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
