package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"
)

type publishedTestStore struct {
	data map[string]json.RawMessage // 按数据类别准备的JSON快照
	ns   int64                      // 所有测试快照的发布时间，单位Unix纳秒
}

func (s publishedTestStore) ReadExternalSnapshot(_ context.Context, kind string) (json.RawMessage, int64, error) {
	if kind == "calendar" {
		return nil, 0, errors.New("模拟读失败")
	}
	return s.data[kind], s.ns, nil
}

func (publishedTestStore) SaveExternalSnapshot(context.Context, string, json.RawMessage, int64) error {
	return errors.New("读取快照不应写入")
}

func TestSnapshotKeepsAvailableCategories(t *testing.T) {
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	svc := &Service{store: publishedTestStore{ns: at.UnixNano(), data: map[string]json.RawMessage{
		"flash":  json.RawMessage("[{\"id\":\"ready\"}]"),
		"quotes": json.RawMessage("[{\"code\":\"XAUUSD\"},{\"code\":5}]"),
	}}}
	got, err := svc.Snapshot(t.Context())
	if err != nil || len(got.Flash) != 1 || !got.Captured["flash"].Equal(at) ||
		len(got.Quotes) != 0 || !slices.Equal(got.Unavailable, []string{"quotes", "calendar"}) {
		t.Fatalf("单类故障不应丢弃其他成功快照: %+v %v", got, err)
	}
}

func TestEvidenceUsesQuoteCaptureTimeAcrossPartialRefresh(t *testing.T) {
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	snapshot := Snapshot{
		Captured: map[string]time.Time{"quotes": at},
		Quotes: []Quote{
			{Code: "XAUUSD", Time: at.Add(-time.Minute).Format(time.RFC3339), CapturedAt: at.Add(-20 * time.Minute)},
			{Code: "COPPER", Time: at.Add(-time.Minute).Format(time.RFC3339), CapturedAt: at},
		},
	}
	got := snapshot.EvidenceAt(at, []string{"贵金属", "有色"})
	if len(got) != 1 || got[0].ID != "COPPER" {
		t.Fatalf("部分更新重新标记了上次保留报价: %+v", got)
	}
}
