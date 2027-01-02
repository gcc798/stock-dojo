package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// ExternalMacroQuote 表示无金十时由 Yahoo Finance 免费兜底的核心外围宏观指标。
type ExternalMacroQuote struct {
	Symbol string  `json:"symbol"`
	Name   string  `json:"name"`
	Price  float64 `json:"price"`
	PctChg float64 `json:"pct_chg"`
	AsOf   string  `json:"as_of"`
	Source string  `json:"source"`
}

var yahooMacroSymbols = []struct {
	symbol string
	name   string
}{
	{"^IXIC", "纳斯达克"},
	{"^GSPC", "标普500"},
	{"GC=F", "COMEX黄金"},
	{"CL=F", "WTI原油"},
	{"CNH=F", "离岸人民币"},
}

// FetchYahooMacroFallback 拉取外围 5 个核心宏观指标（纯免费免 Key），仅在未配置金十或金十不可用时兜底调用。
func (c *Client) FetchYahooMacroFallback(ctx context.Context) ([]ExternalMacroQuote, DataProvenance, error) {
	now := ShanghaiNow()
	var out []ExternalMacroQuote
	var latestAsOf time.Time

	for _, item := range yahooMacroSymbols {
		endpoint := fmt.Sprintf("https://query1.finance.yahoo.com/v8/finance/chart/%s?interval=1d&range=2d", url.PathEscape(item.symbol))
		raw, err := c.observedGet(ctx, "yahoo", "macro_chart", item.symbol, endpoint)
		if err != nil {
			continue
		}
		var resp struct {
			Chart struct {
				Result []struct {
					Meta struct {
						RegularMarketPrice float64 `json:"regularMarketPrice"`
						ChartPreviousClose float64 `json:"chartPreviousClose"`
						RegularMarketTime  int64   `json:"regularMarketTime"`
					} `json:"meta"`
				} `json:"result"`
			} `json:"chart"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Chart.Result) == 0 {
			continue
		}
		meta := resp.Chart.Result[0].Meta
		if meta.RegularMarketPrice <= 0 {
			continue
		}
		pct := 0.0
		if meta.ChartPreviousClose > 0 {
			pct = round2((meta.RegularMarketPrice - meta.ChartPreviousClose) / meta.ChartPreviousClose * 100)
		}
		asOfStr := ""
		if meta.RegularMarketTime > 0 {
			t := time.Unix(meta.RegularMarketTime, 0).In(now.Location())
			asOfStr = t.Format("2006-01-02 15:04:05")
			if t.After(latestAsOf) {
				latestAsOf = t
			}
		}
		out = append(out, ExternalMacroQuote{
			Symbol: item.symbol,
			Name:   item.name,
			Price:  round2(meta.RegularMarketPrice),
			PctChg: pct,
			AsOf:   asOfStr,
			Source: "yahoo",
		})
	}

	qual := QualityOK
	if len(out) == 0 {
		qual = QualityFetchFailed
	} else if len(out) < len(yahooMacroSymbols) {
		qual = QualityPartial
	}
	return out, DataProvenance{
		Source:     "yahoo",
		Quality:    qual,
		AsOf:       latestAsOf,
		ReceivedAt: now,
	}, nil
}
