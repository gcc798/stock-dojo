package market

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// fetchSinaBatchQuotes 从新浪批量快照接口拉取 A 股实时行情与五档盘口（与腾讯组成纯免费报价双活）。
func (c *Client) fetchSinaBatchQuotes(ctx context.Context, codes []string) ([]PoolStock, error) {
	if len(codes) == 0 {
		return nil, nil
	}
	syms := make([]string, 0, len(codes))
	for _, code := range codes {
		syms = append(syms, MarketPrefix(code)+code)
	}
	endpoint := "https://hq.sinajs.cn/list=" + strings.Join(syms, ",")
	raw, err := c.observedGet(ctx, "sina", "batch_quote", fmt.Sprintf("batch=%d", len(codes)), endpoint)
	if err != nil {
		return nil, err
	}
	return parseSinaBatchQuotes(raw), nil
}

func parseSinaBatchQuotes(raw []byte) []PoolStock {
	now := ShanghaiNow()
	var out []PoolStock
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "var hq_str_") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		sym := strings.TrimPrefix(strings.TrimSpace(line[:eq]), "var hq_str_")
		if len(sym) < 8 {
			continue
		}
		mkt := strings.ToLower(sym[:2])
		code := sym[2:8]
		val := strings.Trim(strings.TrimSuffix(strings.TrimSpace(line[eq+1:]), ";"), `"`)
		if val == "" {
			continue
		}
		fields := strings.Split(val, ",")
		if len(fields) < 32 {
			continue
		}
		open := parseFloat(fields[1])
		prev := parseFloat(fields[2])
		price := parseFloat(fields[3])
		high := parseFloat(fields[4])
		low := parseFloat(fields[5])
		if price <= 0 {
			continue
		}
		volShares := parseFloat(fields[8]) // 股
		amtYuan := parseFloat(fields[9])   // 元
		pctChg := 0.0
		openPct := 0.0
		if prev > 0 {
			pctChg = round2((price - prev) / prev * 100)
			if open > 0 {
				openPct = round2((open - prev) / prev * 100)
			}
		}
		// 计算五档买卖盘口总手数与买一封单额（万元）。
		bid1Vol := parseFloat(fields[10])
		bid1Price := parseFloat(fields[11])
		bidTotal := bid1Vol + parseFloat(fields[12]) + parseFloat(fields[14]) + parseFloat(fields[16]) + parseFloat(fields[18])
		askTotal := parseFloat(fields[20]) + parseFloat(fields[22]) + parseFloat(fields[24]) + parseFloat(fields[26]) + parseFloat(fields[28])
		orderImbalance := 0.0
		if bidTotal+askTotal > 0 {
			orderImbalance = round2((bidTotal - askTotal) / (bidTotal + askTotal) * 100)
		}
		bid1AmtWan := 0.0
		if bid1Vol > 0 && bid1Price > 0 {
			bid1AmtWan = round2(bid1Vol * bid1Price / 10000)
		}

		tradeDate := strings.TrimSpace(fields[30])
		clockStr := strings.TrimSpace(fields[31])
		sourceAt, _ := time.ParseInLocation("2006-01-02 15:04:05", tradeDate+" "+clockStr, now.Location())

		name := strings.TrimSpace(fields[0])
		if !utf8.ValidString(name) || strings.ContainsRune(name, '\uFFFD') {
			name = ""
		}
		out = append(out, PoolStock{
			QuoteSource:       "sina",
			SourceAt:          sourceAt,
			ReceivedAt:        now,
			TradeDate:         tradeDate,
			Code:              code,
			Market:            mkt,
			Name:              name,
			Price:             round2(price),
			PrevClose:         round2(prev),
			Open:              round2(open),
			High:              round2(high),
			Low:               round2(low),
			PctChg:            pctChg,
			OpenPct:           openPct,
			Volume:            round2(volShares / 100),
			AmountYi:          round2(amtYuan / 1e8),
			SealAmountYi:      round2(bid1AmtWan / 10000),
			OrderImbalancePct: orderImbalance,
		})
	}
	return out
}
