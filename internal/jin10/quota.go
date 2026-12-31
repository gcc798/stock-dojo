package jin10

import (
	"errors"
	"time"

	"stock-dojo/internal/market"
)

const (
	// dailyLimit 每个工具每个北京时间自然日的调用上限
	dailyLimit = 1500
	// backgroundLimit 后台采集可使用的每工具每日配额
	backgroundLimit = 1200
)

var errDailyLimit = errors.New("金十工具今日调用额度用尽")

func (c *Client) reserve(tool string, background, exhausted bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	today := market.ShanghaiNow().Format(time.DateOnly)
	if c.budgetDay != today {
		c.budgetDay = today
		c.counts = make(map[string]int)
	}
	if exhausted {
		c.counts[tool] = dailyLimit
		return nil
	}
	limit := dailyLimit
	if background {
		limit = backgroundLimit
	}
	if c.counts[tool] >= limit {
		return errDailyLimit
	}
	c.counts[tool]++
	return nil
}
