package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// FetchTencentKlines 从腾讯公开前复权接口拉取任意 A 股的日 / 周 / 月 K 线（支持沪深主板、创业板、科创板、北交所）。
func (c *Client) FetchTencentKlines(ctx context.Context, stock StockInfo, period KlinePeriod, limit int) ([]DailyBar, error) {
	if limit <= 0 {
		limit = defaultRecentBarDays
	}
	if period == "" {
		period = PeriodDay
	}
	if period != PeriodDay && period != PeriodWeek && period != PeriodMonth {
		return nil, fmt.Errorf("不支持的 K 线周期: %s", period)
	}
	mkt := stock.Market
	if mkt == "" {
		mkt = MarketPrefix(stock.Code)
	}
	sym := mkt + stock.Code
	endpoint := fmt.Sprintf(
		"https://web.ifzq.gtimg.cn/appstock/app/fqkline/get?param=%s,%s,,,%d,qfq",
		sym, string(period), limit,
	)
	raw, err := c.observedGet(ctx, "tencent", "fqkline_"+string(period), stock.Code, endpoint)
	if err != nil {
		return nil, err
	}
	return parseTencentFqKlines(raw, sym, period)
}

func parseTencentFqKlines(raw []byte, sym string, period KlinePeriod) ([]DailyBar, error) {
	var resp struct {
		Code int                        `json:"code"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Code != 0 {
		return nil, errors.New("腾讯前复权 K 线响应无效")
	}
	stockRaw, ok := resp.Data[sym]
	if !ok {
		return nil, errors.New("腾讯前复权 K 线缺少对应标的")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stockRaw, &fields); err != nil {
		return nil, err
	}
	// 优先读取前复权键（qfqday / qfqweek / qfqmonth），若无除权记录腾讯会退回不带前缀的 day / week / month。
	var rowsRaw json.RawMessage
	for _, key := range []string{"qfq" + string(period), string(period)} {
		if v, exists := fields[key]; exists && len(v) > 2 {
			rowsRaw = v
			break
		}
	}
	if len(rowsRaw) == 0 {
		return nil, errors.New("腾讯前复权 K 线数据为空")
	}
	var rows [][]any
	if err := json.Unmarshal(rowsRaw, &rows); err != nil {
		return nil, err
	}

	bars := make([]DailyBar, 0, len(rows))
	var prevClose float64
	for _, row := range rows {
		if len(row) < 6 {
			continue
		}
		tradeDate := strings.TrimSpace(anyToString(row[0]))
		open := anyToFloat(row[1])
		closeP := anyToFloat(row[2])
		high := anyToFloat(row[3])
		low := anyToFloat(row[4])
		vol := anyToFloat(row[5]) // 成交量（手）
		if tradeDate == "" || closeP <= 0 {
			continue
		}
		pctChg := 0.0
		if prevClose > 0 {
			pctChg = round2((closeP - prevClose) / prevClose * 100)
		}
		prevClose = closeP
		bars = append(bars, DailyBar{
			TradeDate: tradeDate,
			Open:      round2(open),
			Close:     round2(closeP),
			High:      round2(high),
			Low:       round2(low),
			Volume:    round2(vol),
			PctChg:    pctChg,
		})
	}
	if len(bars) == 0 {
		return nil, errors.New("腾讯前复权 K 线无有效记录")
	}
	return bars, nil
}

// fetchTencentStockMatches 通过腾讯公开证券联想接口按代码、中文简称或拼音首字母搜索 A 股标的。
func (c *Client) fetchTencentStockMatches(ctx context.Context, keyword string) ([]StockInfo, error) {
	endpoint := "https://smartbox.gtimg.cn/s3/?v=2&t=all&c=1&q=" + url.QueryEscape(keyword)
	raw, err := c.observedGet(ctx, "tencent", "stock_search", keyword, endpoint)
	if err != nil {
		return nil, err
	}
	text := string(raw)
	firstQuote := strings.IndexByte(text, '"')
	lastQuote := strings.LastIndexByte(text, '"')
	if firstQuote < 0 || lastQuote <= firstQuote {
		return nil, nil
	}
	payload := text[firstQuote+1 : lastQuote]
	if payload == "" || payload == "N" {
		return nil, nil
	}

	var out []StockInfo
	seen := map[string]bool{}
	for _, entry := range strings.Split(payload, "^") {
		parts := strings.Split(entry, "~")
		if len(parts) < 5 {
			continue
		}
		mkt := strings.ToLower(strings.TrimSpace(parts[0]))
		code := strings.TrimSpace(parts[1])
		name := decodeUnicodeEscapes(strings.TrimSpace(parts[2]))
		if (mkt != "sh" && mkt != "sz" && mkt != "bj") || !isLikelyAShareCode(code) || name == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, StockInfo{
			Code:   code,
			Market: mkt,
			Name:   name,
		})
		if len(out) >= 10 {
			break
		}
	}
	return out, nil
}

func decodeUnicodeEscapes(s string) string {
	if !strings.Contains(s, `\u`) {
		return s
	}
	var decoded string
	if err := json.Unmarshal([]byte(`"`+strings.ReplaceAll(s, `"`, `\"`)+`"`), &decoded); err == nil {
		return decoded
	}
	return s
}

func anyToString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
