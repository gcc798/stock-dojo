package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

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

func (c *Client) fetchEMKlines(ctx context.Context, stock StockInfo, limit int) ([]DailyBar, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2his.eastmoney.com/api/qt/stock/kline/get?secid=%s&fields1=f1,f2,f3,f4,f5,f6&fields2=f51,f52,f53,f54,f55,f56,f57,f58,f59,f60,f61&klt=101&fqt=1&end=20500101&lmt=%d", secid, limit)
	raw, err := c.observedGet(ctx, "eastmoney", "daily_kline", stock.Code, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			Klines []string `json:"klines"` // 供应商返回的逐交易日K线
		} `json:"data"` // 接口的结构化业务数据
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
			PreClose float64  `json:"preClose"` // 供应商返回的上一交易日收盘价
			Trends   []string `json:"trends"`   // 东财分时接口返回的原始采样行
		} `json:"data"` // 接口的结构化业务数据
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
