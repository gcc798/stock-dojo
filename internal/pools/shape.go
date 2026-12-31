package pools

import (
	"stock-dojo/internal/market"
)

// Shape 表示均线相对位置和最近三日表现，空字段表示历史长度不足。
type Shape struct {
	MA5Pct      *float64 `json:"ma5_pct,omitempty"`       // 当前参考价相对五日均线的百分比偏离
	MA10Pct     *float64 `json:"ma10_pct,omitempty"`      // 当前参考价相对十日均线的百分比偏离
	MA20Pct     *float64 `json:"ma20_pct,omitempty"`      // 当前参考价相对二十日均线的百分比偏离
	BelowMA5    bool     `json:"below_ma5"`               // 是否已确认低于五日均线
	BelowMA10   bool     `json:"below_ma10"`              // 是否已确认低于十日均线
	ThreeDayPct *float64 `json:"three_day_pct,omitempty"` // 过去三个交易日的累计收盘涨跌百分比
	Warnings    []string `json:"warnings,omitempty"`      // 按均线、量价和最近入池时间生成的软提示
}

// computeShape 用近 20 根日 K 计算均线位置，以最近两根收盘 K 判断破位软预警。
func computeShape(bars []market.DailyBar, quote *market.PoolStock, lastHit string, dates []string) Shape {
	var out Shape
	if len(bars) > 0 {
		n := len(bars)
		price := bars[n-1].Close
		if quote != nil {
			price = quote.Price
		}
		out.MA5Pct = relativeToMA(bars, price, 5)
		out.MA10Pct = relativeToMA(bars, price, 10)
		out.MA20Pct = relativeToMA(bars, price, 20)
		out.BelowMA5 = out.MA5Pct != nil && *out.MA5Pct < 0
		out.BelowMA10 = out.MA10Pct != nil && *out.MA10Pct < 0
		if n >= 4 && bars[n-4].Close > 0 {
			pct := (bars[n-1].Close/bars[n-4].Close - 1) * 100
			out.ThreeDayPct = &pct
		}
		if n >= 11 {
			latest, prev := bars[n-1], bars[n-2]
			currentMA := relativeToMA(bars, latest.Close, 10)
			prevMA := relativeToMA(bars[:n-1], prev.Close, 10)
			if currentMA != nil && prevMA != nil && *currentMA < 0 && *prevMA < 0 &&
				latest.Close < latest.Open && historicalVolumeRatio(bars, n-1) >= 1.3 {
				out.Warnings = append(out.Warnings, "连续两日跌破10日线 · 放量收阴")
			}
		}
	}
	knownDates := make(map[string]bool)
	for _, date := range dates {
		if date > lastHit {
			knownDates[date] = true
		}
	}
	for _, bar := range bars {
		if bar.TradeDate > lastHit {
			knownDates[bar.TradeDate] = true
		}
	}
	if len(knownDates) > 15 {
		out.Warnings = append(out.Warnings, "超过15个交易日未再入池")
	}
	return out
}

func relativeToMA(bars []market.DailyBar, price float64, days int) *float64 {
	if len(bars) < days || price <= 0 {
		return nil
	}
	var sum float64
	for _, bar := range bars[len(bars)-days:] {
		if bar.Close <= 0 {
			return nil
		}
		sum += bar.Close
	}
	pct := (price*float64(days)/sum - 1) * 100
	return &pct
}

func historicalVolumeRatio(series []market.DailyBar, index int) float64 {
	// days 计算历史量比时使用的前置平均窗口交易日数
	const days = 5
	if index < days {
		return 0
	}
	var prior float64
	for _, bar := range series[index-days : index] {
		prior += bar.Volume
	}
	if prior <= 0 {
		return 0
	}
	return series[index].Volume * days / prior
}
