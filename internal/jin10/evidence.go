package jin10

import (
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/market"
)

// Evidence 是单次研判可引用的外部证据，携带原始内容时点及链接。
type Evidence struct {
	Kind string    `json:"kind"`          // 证据类别，可为快讯、日历或报价
	ID   string    `json:"id,omitempty"`  // 上游快讯标识或报价品种代码
	Text string    `json:"text"`          // 用于研判的紧凑证据文本
	At   time.Time `json:"at"`            // 该条证据的原始事件或行情时间
	URL  string    `json:"url,omitempty"` // 可供用户核对的原文链接
}

// EvidenceAt 限定外部数据的时效与相关性，避免将整个快讯流注入模型。
func (s Snapshot) EvidenceAt(asOf time.Time, sectors []string) []Evidence {
	if asOf.IsZero() {
		return nil
	}
	var evidence []Evidence
	addRecentStories := func() {
		for _, story := range s.Flash {
			label := strings.TrimSpace(story.Title)
			if label == "" {
				label = story.Content
			}
			at := parseEventTime(story.Time)
			if at.IsZero() || at.After(asOf) || asOf.Sub(at) > 4*time.Hour || !related(label, sectors) {
				continue
			}
			evidence = append(evidence, Evidence{Kind: "flash", ID: story.ID, Text: trimRunes(label, 140), At: at, URL: story.URL})
			if len(evidence) >= 3 {
				return
			}
		}
	}
	if freshVersion(s.Captured["flash"], asOf, 20*time.Minute) {
		addRecentStories()
	}
	if freshVersion(s.Captured["calendar"], asOf, 2*time.Hour) {
		for _, event := range s.Calendar {
			at := parseEventTime(event.Time)
			if at.IsZero() || at.Before(asOf.Add(-2*time.Hour)) || at.After(asOf.Add(4*time.Hour)) || fmt.Sprint(event.Star) != "3" {
				continue
			}
			text := event.Title
			if at.After(asOf) {
				text += "（待公布）"
			} else if event.Actual != nil && fmt.Sprint(event.Actual) != "" {
				text += fmt.Sprintf("（实际 %v，预期 %v）", event.Actual, event.Consensus)
			}
			evidence = append(evidence, Evidence{Kind: "calendar", Text: trimRunes(text, 140), At: at})
			break
		}
	}
	if freshVersion(s.Captured["quotes"], asOf, 15*time.Minute) {
		for _, quote := range s.Quotes {
			if !quote.CapturedAt.IsZero() && !freshVersion(quote.CapturedAt, asOf, 15*time.Minute) {
				continue
			}
			at := parseEventTime(quote.Time)
			if at.IsZero() || at.After(asOf) || asOf.Sub(at) > 15*time.Minute || !relatedQuote(quote.Code, sectors) {
				continue
			}
			text := fmt.Sprintf("%s %s，报价 %v，涨跌幅 %v", quote.Name, quote.Code, quote.Last, quote.Change)
			evidence = append(evidence, Evidence{Kind: "quote", ID: quote.Code, Text: text, At: at})
			break
		}
	}
	return evidence
}

func related(text string, sectors []string) bool {
	for _, sector := range sectors {
		if len([]rune(sector)) >= 2 && strings.Contains(text, sector) {
			return true
		}
	}
	for _, keyword := range []string{"央行", "美联储", "人民币", "中国证监会", "国务院", "关税"} {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

func relatedQuote(code string, sectors []string) bool {
	terms := map[string][]string{"XAUUSD": {"黄金", "贵金属"}, "USOIL": {"原油", "石油", "油气", "化工"}, "COPPER": {"铜", "有色"}, "USDCNH": {"出口", "外贸", "外汇"}}
	for _, sector := range sectors {
		for _, term := range terms[code] {
			if strings.Contains(sector, term) {
				return true
			}
		}
	}
	return false
}

func freshVersion(captured, asOf time.Time, maxAge time.Duration) bool {
	return !captured.IsZero() && !captured.After(asOf) && asOf.Sub(captured) <= maxAge
}

func parseEventTime(value any) time.Time {
	switch v := value.(type) {
	case string:
		for _, layout := range []string{time.RFC3339, time.DateTime} {
			if at, err := time.ParseInLocation(layout, v, market.ShanghaiNow().Location()); err == nil {
				return at
			}
		}
	case float64:
		if v >= 1e12 {
			return time.UnixMilli(int64(v))
		}
		if v > 1e9 {
			return time.Unix(int64(v), 0)
		}
	}
	return time.Time{}
}
