package market

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// TelegraphItem 表示财联社免费盘中电报快讯（用于无金十或额度耗尽时的免费接管）。
type TelegraphItem struct {
	Title       string `json:"title"`
	Content     string `json:"content"`
	PublishedAt string `json:"published_at"`
	Source      string `json:"source"`
}

// FetchCLSTelegraph 拉取财联社公开电报流（纯免费、免 Key），用于盘中突发题材与催化归因。
func (c *Client) FetchCLSTelegraph(ctx context.Context, limit int) ([]TelegraphItem, DataProvenance, error) {
	if limit <= 0 || limit > 30 {
		limit = 15
	}
	now := ShanghaiNow()
	endpoint := fmt.Sprintf("https://www.cls.cn/nodeapi/telegraphList?app=CailianpressWeb&os=web&rn=%d", limit)
	raw, err := c.observedGet(ctx, "cls", "telegraph", "latest", endpoint)
	if err != nil {
		return nil, DataProvenance{Source: "cls", Quality: QualityFetchFailed, ReceivedAt: now, Note: err.Error()}, err
	}
	var resp struct {
		Data struct {
			RollData []struct {
				Title   string `json:"title"`
				Content string `json:"content"`
				CTime   int64  `json:"ctime"`
			} `json:"roll_data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, DataProvenance{Source: "cls", Quality: QualityFetchFailed, ReceivedAt: now, Note: err.Error()}, err
	}

	out := make([]TelegraphItem, 0, len(resp.Data.RollData))
	var latestAsOf time.Time
	for _, r := range resp.Data.RollData {
		title := strings.TrimSpace(r.Title)
		content := strings.TrimSpace(r.Content)
		if title == "" && content == "" {
			continue
		}
		pub := ""
		if r.CTime > 0 {
			t := time.Unix(r.CTime, 0).In(now.Location())
			pub = t.Format("2006-01-02 15:04:05")
			if t.After(latestAsOf) {
				latestAsOf = t
			}
		}
		out = append(out, TelegraphItem{
			Title:       title,
			Content:     content,
			PublishedAt: pub,
			Source:      "cls",
		})
	}
	qual := QualityOK
	if len(out) == 0 {
		qual = QualityMissing
	}
	return out, DataProvenance{
		Source:     "cls",
		Quality:    qual,
		AsOf:       latestAsOf,
		ReceivedAt: now,
	}, nil
}
