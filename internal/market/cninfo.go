package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// fetchCninfoNotices 从巨潮资讯法定披露公开接口拉取 A 股个股近期公告（免费无 Key，覆盖沪深京全市场）。
func (c *Client) fetchCninfoNotices(ctx context.Context, stock StockInfo) ([]NewsItem, error) {
	code := ExtractCode(stock.Code)
	if code == "" {
		return nil, nil
	}
	mkt := stock.Market
	if mkt == "" {
		mkt = MarketPrefix(code)
	}
	column := "szse"
	if mkt == "sh" {
		column = "sse"
	} else if mkt == "bj" {
		column = "third"
	}
	now := ShanghaiNow()
	seDate := fmt.Sprintf("%s~%s", now.AddDate(0, 0, -45).Format(time.DateOnly), now.Format(time.DateOnly))
	params := url.Values{}
	params.Set("pageNum", "1")
	params.Set("pageSize", "8")
	params.Set("column", column)
	params.Set("tabName", "fulltext")
	params.Set("stock", code)
	params.Set("seDate", seDate)
	params.Set("isHLtitle", "false")

	endpoint := "https://www.cninfo.com.cn/new/hisAnnouncement/query?" + params.Encode()
	raw, err := c.observedGet(ctx, "cninfo", "stock_notices", code, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Announcements []struct {
			Title   string `json:"announcementTitle"`
			TimeMS  int64  `json:"announcementTime"`
			SecCode string `json:"secCode"`
		} `json:"announcements"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}

	out := make([]NewsItem, 0, len(resp.Announcements))
	for _, item := range resp.Announcements {
		if item.SecCode != "" && item.SecCode != code {
			continue
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			continue
		}
		pub := ""
		if item.TimeMS > 0 {
			pub = time.UnixMilli(item.TimeMS).In(now.Location()).Format(time.DateOnly)
		}
		out = append(out, NewsItem{
			Title:       title,
			PublishedAt: pub,
			Kind:        "公告",
		})
		if len(out) >= 6 {
			break
		}
	}
	return out, nil
}
