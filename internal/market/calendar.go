package market

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

const tradingCalendarCacheTTL = 6 * time.Hour // 交易所交易日历内存缓存有效期

type cachedTradingDates struct {
	dates   []string  // 已排序去重的交易所交易日列表（YYYY-MM-DD）
	fetched time.Time // 拉取日历的时刻
}

// MarketClock 描述给定上海时刻下 A 股市场的权威时间与交易日历状态。
// 严格区分当前物理时间、市场交易阶段与数据归属交易日，避免休市日或盘前把上个交易日数据错标为当日。
type MarketClock struct {
	Now              time.Time // 当前上海时间
	Today            string    // 当前自然日（YYYY-MM-DD，上海时区）
	Weekday          string    // 中文星期（周一至周日）
	IsTradingDay     bool      // 今日是否为交易所交易日（由交易日历确认；日历缺失时按工作日兜底）
	CalendarVerified bool      // 是否已通过交易所交易日历核验（用于识别法定节假日）
	MarketPhase      string    // 精确市场阶段：非交易日休市 / 盘前未开市 / 集合竞价 / 盘中实时 / 午间休市 / 盘后收盘
	LatestTradingDay string    // 当前时刻下最近一个已开市（当日已开市或此前已完成）的交易日（YYYY-MM-DD）
	NextTradingDay   string    // 下一个尚未开市的交易日（YYYY-MM-DD，日历覆盖未来日期时有效）
}

// IsCurrentTradingDayOpen 判断今日是否为交易日且已进入开盘阶段（09:15 及之后）。
func (mc MarketClock) IsCurrentTradingDayOpen() bool {
	return mc.IsTradingDay && mc.LatestTradingDay == mc.Today && mc.Today != ""
}

// IsClosedPhase 判断当前是否处于非交易或已收盘状态（适合复用收盘缓存）。
func (mc MarketClock) IsClosedPhase() bool {
	return IsClosedPhase(mc.MarketPhase)
}

// IsClosedPhase 判断给定市场阶段是否处于非交易或已收盘状态。
func IsClosedPhase(phase string) bool {
	return phase == "盘后收盘" || phase == "非交易日休市" || phase == "盘前未开市"
}

// NormalizeTradeDate 将上游返回的原始日期校准到权威交易日。
// 任何落在非交易日、或盘前被错标为今日自然日的日期，都会被收敛到 LatestTradingDay。
func (mc MarketClock) NormalizeTradeDate(raw string) string {
	cleaned := formatCompactDate(strings.TrimSpace(raw))
	if len(cleaned) > 10 {
		cleaned = cleaned[:10]
	}
	if _, err := time.Parse(time.DateOnly, cleaned); err != nil {
		return mc.LatestTradingDay
	}
	if mc.LatestTradingDay != "" && cleaned > mc.LatestTradingDay {
		return mc.LatestTradingDay
	}
	if cleaned == mc.Today && !mc.IsCurrentTradingDayOpen() && mc.LatestTradingDay != "" {
		return mc.LatestTradingDay
	}
	return cleaned
}

// FormatPromptHeader 生成注入给 Agent 系统提示词的权威时间与交易日历锚点。
func (mc MarketClock) FormatPromptHeader() string {
	var b strings.Builder
	fmt.Fprintf(&b, "- 当前北京时间：%s（%s）\n", mc.Now.Format("2006-01-02 15:04"), mc.Weekday)
	if mc.IsTradingDay {
		fmt.Fprintf(&b, "- A 股市场状态：今日是交易日，当前处于「%s」\n", mc.MarketPhase)
	} else {
		fmt.Fprintf(&b, "- A 股市场状态：今日休市（%s，未开盘）\n", mc.MarketPhase)
	}
	if mc.LatestTradingDay != "" {
		if mc.IsCurrentTradingDayOpen() {
			fmt.Fprintf(&b, "- 当前数据归属交易日：%s\n", mc.LatestTradingDay)
		} else {
			fmt.Fprintf(&b, "- 最近已完成交易日：%s（所有 A 股盘面、涨跌停、个股涨跌幅与收盘盈亏均属于该交易日，而非今日 %s）\n", mc.LatestTradingDay, mc.Today)
		}
	}
	if mc.NextTradingDay != "" {
		fmt.Fprintf(&b, "- 下一个 A 股交易日：%s\n", mc.NextTradingDay)
	}
	return b.String()
}

// ResolveMarketClock 根据给定上海时间和交易所交易日历列表，确定性地解析当前市场时钟。
// tradingDates 为空时自动按“周一至周五为交易日”兜底，并标记 CalendarVerified=false。
func ResolveMarketClock(now time.Time, tradingDates []string) MarketClock {
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	local := now.In(tz)
	today := local.Format(time.DateOnly)
	hm := local.Hour()*100 + local.Minute()
	mc := MarketClock{
		Now:     local,
		Today:   today,
		Weekday: zhWeekday(local.Weekday()),
	}

	sorted := normalizeTradingDates(tradingDates)
	// 仅当日历覆盖到今日或未来日期（如扶摇交易所日历）时，才能权威判断今日是否为法定节假日；
	// 若日历仅来自历史已收盘日 K（最大日期早于今日），则今日是否开市按工作日兜底，但休市/盘前仍优先取历史最新交易日。
	if len(sorted) > 0 && sorted[len(sorted)-1] >= today {
		mc.CalendarVerified = true
		mc.IsTradingDay = slices.Contains(sorted, today)
		if mc.IsTradingDay && hm >= 915 {
			mc.LatestTradingDay = today
		} else {
			for i := len(sorted) - 1; i >= 0; i-- {
				if sorted[i] < today {
					mc.LatestTradingDay = sorted[i]
					break
				}
			}
		}
		if mc.IsTradingDay && hm < 915 {
			mc.NextTradingDay = today
		} else {
			for _, d := range sorted {
				if d > today {
					mc.NextTradingDay = d
					break
				}
			}
		}
	} else {
		mc.IsTradingDay = local.Weekday() != time.Saturday && local.Weekday() != time.Sunday
		if mc.IsTradingDay && hm >= 915 {
			mc.LatestTradingDay = today
		} else if len(sorted) > 0 {
			mc.LatestTradingDay = sorted[len(sorted)-1]
		} else {
			prev := local.AddDate(0, 0, -1)
			for prev.Weekday() == time.Saturday || prev.Weekday() == time.Sunday {
				prev = prev.AddDate(0, 0, -1)
			}
			mc.LatestTradingDay = prev.Format(time.DateOnly)
		}
		if mc.IsTradingDay && hm < 915 {
			mc.NextTradingDay = today
		} else {
			next := local.AddDate(0, 0, 1)
			for next.Weekday() == time.Saturday || next.Weekday() == time.Sunday {
				next = next.AddDate(0, 0, 1)
			}
			mc.NextTradingDay = next.Format(time.DateOnly)
		}
	}

	switch {
	case !mc.IsTradingDay:
		mc.MarketPhase = "非交易日休市"
	case hm < 915:
		mc.MarketPhase = "盘前未开市"
	case hm >= 915 && hm < 930:
		mc.MarketPhase = "集合竞价"
	case (hm >= 930 && hm <= 1130) || (hm >= 1300 && hm < 1500):
		mc.MarketPhase = "盘中实时"
	case hm > 1130 && hm < 1300:
		mc.MarketPhase = "午间休市"
	default:
		mc.MarketPhase = "盘后收盘"
	}
	return mc
}

func normalizeTradingDates(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		d := formatCompactDate(strings.TrimSpace(item))
		if len(d) != 10 {
			continue
		}
		if _, err := time.Parse(time.DateOnly, d); err != nil {
			continue
		}
		out = append(out, d)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func zhWeekday(wd time.Weekday) string {
	switch wd {
	case time.Monday:
		return "周一"
	case time.Tuesday:
		return "周二"
	case time.Wednesday:
		return "周三"
	case time.Thursday:
		return "周四"
	case time.Friday:
		return "周五"
	case time.Saturday:
		return "周六"
	default:
		return "周日"
	}
}

// MarketClock 读取带 6 小时内存缓存的交易所交易日历，返回给定时刻的权威市场时钟。
func (c *Client) MarketClock(ctx context.Context, now time.Time) MarketClock {
	if now.IsZero() {
		now = ShanghaiNow()
	}
	if c == nil {
		return ResolveMarketClock(now, nil)
	}
	dates := c.cachedTradingDates(now)
	if len(dates) == 0 && ctx != nil {
		fetched := c.FetchPoolTradingDates(ctx)
		if len(fetched) > 0 {
			dates = normalizeTradingDates(fetched)
			c.mu.Lock()
			c.tradingDates = &cachedTradingDates{dates: dates, fetched: time.Now()}
			c.mu.Unlock()
		}
	}
	return ResolveMarketClock(now, dates)
}

// CachedMarketClock 仅使用内存已缓存的交易日历返回权威市场时钟（0ms，不发起任何网络请求）。
func (c *Client) CachedMarketClock(now time.Time) MarketClock {
	if now.IsZero() {
		now = ShanghaiNow()
	}
	if c == nil {
		return ResolveMarketClock(now, nil)
	}
	return ResolveMarketClock(now, c.cachedTradingDates(now))
}

// SetTradingDatesForTest 为单元测试注入确定性的交易所交易日历，避免触发外部网络请求。
func (c *Client) SetTradingDatesForTest(dates []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.tradingDates = &cachedTradingDates{dates: normalizeTradingDates(dates), fetched: time.Now()}
	c.mu.Unlock()
}

func (c *Client) cachedTradingDates(now time.Time) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tradingDates == nil || len(c.tradingDates.dates) == 0 {
		return nil
	}
	if time.Since(c.tradingDates.fetched) > tradingCalendarCacheTTL {
		return nil
	}
	// 跨自然日后强制失效，避免新一天沿用昨日日历快照。
	if c.tradingDates.fetched.In(now.Location()).Format(time.DateOnly) != now.Format(time.DateOnly) {
		return nil
	}
	return c.tradingDates.dates
}
