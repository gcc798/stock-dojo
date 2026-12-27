package lesson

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
	rows := map[string]Source{"a:1": {Text: "不是同时第一"}, "b:1": {Text: "另一个规则"}}
	card := Card{Points: [][4]string{{"定义", "不能直接认定", "a:1", "不是同时第一"}}}
	if err := Check(card, rows); err != nil {
		t.Fatal(err)
	}
	card.Points[0][3] = "必须同时第一"
	if Check(card, rows) == nil {
		t.Fatal("引文错配")
	}
	card.Points[0][3] = "不是同时第一"
	card.Points = append(card.Points, [4]string{"规则", "错误归因", "b:1", "另一个规则"})
	if Check(card, rows) == nil {
		t.Fatal("跨课混入")
	}
}
