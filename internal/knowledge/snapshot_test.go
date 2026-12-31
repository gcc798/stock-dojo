package knowledge

import (
	"context"
	"strings"
	"testing"
	"time"
)

type evidenceRepo struct {
	Repository // 测试使用的知识查询接口
}

func (evidenceRepo) Lookup(_ context.Context, id string) (Source, error) { return Source{ID: id}, nil }
func TestCompare(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Symbol: "样本", At: "2026-12-25T09:30", Holding: "已持仓", Period: "日内", Topic: "low-sideways", Facts: map[string]string{"早盘高开": "满足", "下探未跌破关键点位": "满足", "金额流入": "不满足"}}
	for _, tc := range []struct {
		value, want string // 该用例传入的待分析数据，该用例预期的结果
	}{{"满足", "已列前提均满足"}, {"未知", "信息不足"}, {"冲突", "证据冲突，请先核实"}, {"不满足", "不符合所列前提"}} {
		s.Facts["早盘下探未放量"] = tc.value
		a, err := Compare(t.Context(), evidenceRepo{}, s, now)
		if err != nil || a.Title != tc.want || len(a.Sources) != 2 || !strings.Contains(a.Message, "不能推导") {
			t.Fatal(tc, a, err)
		}
	}
	s.At = "2026-12-26T20:01"
	if _, err := Compare(t.Context(), evidenceRepo{}, s, now); err == nil {
		t.Fatal("未来时间未拒绝")
	}
}
