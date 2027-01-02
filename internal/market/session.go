package market

import (
	"context"
	"strconv"
	"strings"
	"time"
)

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

func formatCompactDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) == 8 && !strings.Contains(raw, "-") {
		return raw[:4] + "-" + raw[4:6] + "-" + raw[6:8]
	}
	return raw
}

// FetchPoolTradingDates 已配置扶摇时读取扶摇交易所日历，未配置时以腾讯上证指数前复权日 K 日期序列作为权威免费备源。
func (c *Client) FetchPoolTradingDates(ctx context.Context) []string {
	if c.FuyaoConfigured() {
		if !c.HasFuyao() {
			return nil
		}
		return c.fuyaoTradingDates(ctx)
	}
	bars, err := c.FetchTencentKlines(ctx, StockInfo{Code: "000001", Market: "sh"}, PeriodDay, 120)
	if err != nil {
		return nil
	}
	dates := make([]string, 0, len(bars))
	for _, bar := range bars {
		dates = append(dates, bar.TradeDate)
	}
	return dates
}
