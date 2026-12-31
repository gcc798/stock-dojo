package market

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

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
