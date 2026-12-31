package jin10

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestEvidenceAtFiltersFutureAndUnrelatedRecords(t *testing.T) {
	at := time.Date(2026, 12, 29, 10, 15, 0, 0, time.FixedZone("Asia/Shanghai", 8*3600))
	previous := at.Add(-3 * time.Minute)
	snapshot := Snapshot{
		Captured: map[string]time.Time{"flash": previous, "quotes": previous, "calendar": previous},
		Flash: []Story{
			{ID: "relevant", Title: "有色金属行业政策公布", Time: previous.Format(time.RFC3339)},
			{ID: "later", Title: "有色金属盘后公告", Time: at.Add(5 * time.Minute).Format(time.RFC3339)},
			{ID: "unrelated", Title: "海外体育新闻", Time: previous.Format(time.RFC3339)},
		},
		Quotes:   []Quote{{Code: "XAUUSD", Last: 2000, Time: previous.Format(time.RFC3339)}, {Code: "COPPER", Last: 5, Time: previous.Format(time.RFC3339)}},
		Calendar: []Event{{Time: at.Add(time.Hour).Format(time.RFC3339), Star: 3, Title: "定时公布数据", Actual: "不应提前读取"}},
	}
	items := snapshot.EvidenceAt(at, []string{"有色金属"})
	if len(items) != 3 || !slices.ContainsFunc(items, func(e Evidence) bool { return e.ID == "relevant" }) ||
		!slices.ContainsFunc(items, func(e Evidence) bool { return e.ID == "COPPER" }) {
		t.Fatalf("外部证据应仅包含关联事件、对应报价及临近窗口：%+v", items)
	}
	if slices.ContainsFunc(items, func(e Evidence) bool {
		return e.ID == "later" || e.ID == "unrelated" || e.ID == "XAUUSD" || strings.Contains(e.Text, "不应提前读取")
	}) {
		t.Fatalf("外部证据混入未发生或无关内容：%+v", items)
	}
}
