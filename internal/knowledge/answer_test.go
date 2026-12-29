package knowledge

import (
	"strings"
	"testing"
)

func TestBoundaries(t *testing.T) {
	for _, q := range []string{"三一战法适用于所有股票的固定止损百分比？", "只知道股票简称，今天满足三一吗？", "这只票能买入吗"} {
		if text := Boundary(q); text == "" || strings.Contains(text, "第一") || strings.Contains(text, "出局") {
			t.Fatalf("不应扩展规则 %s", text)
		}
	}
}
func TestEvidence(t *testing.T) {
	rows := map[string]Source{"a:1": {Text: "不是同时第一", Revision: "r1"}, "b:1": {Text: "另一个规则"}}
	card := Card{Points: []TeachingPoint{{Label: "定义", Text: "不能直接认定", Evidence: []EvidenceRef{{PassageID: "a:1", Quote: "不是同时第一", SourceRevision: "r1"}}}}}
	if err := Check(card, rows); err != nil {
		t.Fatal(err)
	}
	card.Points[0].Evidence[0].Quote = "必须同时第一"
	if Check(card, rows) == nil {
		t.Fatal("引文错配")
	}
	card.Points[0].Evidence[0].Quote = "不是同时第一"
	card.Points = append(card.Points, TeachingPoint{Label: "规则", Text: "错误归因", Evidence: []EvidenceRef{{PassageID: "b:1", Quote: "另一个规则"}}})
	if Check(card, rows) == nil {
		t.Fatal("跨课混入")
	}
}

func TestTeachingPointRejectsChangedRevision(t *testing.T) {
	point := TeachingPoint{Label: "规则", Text: "不要猜测", Evidence: []EvidenceRef{{PassageID: "a:1", Quote: "原句", SourceRevision: "r1"}}}
	if point.Check("a", map[string]Source{"a:1": {Text: "原句", Revision: "r2"}}) == nil {
		t.Fatal("课稿修订变化后仍使用了旧要点")
	}
}
