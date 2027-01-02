package llm

import (
	"slices"
	"strings"
	"testing"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
)

func TestFusion(t *testing.T) {
	ids := retrieval.Fuse([]string{"exact", "x", "y", "z"}, []string{"z", "y", "x", "new"})
	if len(ids) != 5 || slices.Index(ids, "exact") > 1 || !slices.Equal(ids, retrieval.Fuse([]string{"exact", "x", "y", "z"}, []string{"z", "y", "x", "new"})) {
		t.Fatal(ids)
	}
}

func TestFusionReservesSecondLexicalHit(t *testing.T) {
	lexical := []string{"case", "definition", "a", "b", "c", "d", "e"}
	dense := []string{"a", "b", "c", "d", "e", "case"}
	got := retrieval.Fuse(lexical, dense)
	if !slices.Contains(got[:4], "definition") {
		t.Fatalf("仅全文命中的定义段被语义候选挤出：%v", got)
	}
}
func TestExactOnly(t *testing.T) {
	src := knowledge.Source{ID: "a:1", Text: strings.Repeat("并不保证上涨。", 70)}
	choices := candidates([]knowledge.Source{src})
	if len(choices) < 2 {
		t.Fatal("缺少后续原文")
	}
	for i := range choices {
		a := selected(choices, i+1)
		if a.Sources[0] != src || !strings.Contains(src.Text, a.Points[0][1]) || a.Points[0][2] != src.ID {
			t.Fatal(a)
		}
	}
	for _, index := range []int{-1, 0, len(choices) + 1} {
		if len(selected(choices, index).Points) > 0 {
			t.Fatal("不能引用无效编号")
		}
	}
}
func TestPreserveNegative(t *testing.T) {
	card := knowledge.Card{Points: []knowledge.TeachingPoint{{Label: "定义", Text: "不能推出", Evidence: []knowledge.EvidenceRef{{PassageID: "a:4", Quote: "那不是"}}}}}
	rows := []knowledge.Source{{ID: "a:4", Text: "三个第一就是三一吗？那不是。先看范围。"}, {ID: "b:9", Text: "其他课程"}}
	items := grounded(&card, rows)
	if len(items) != 1 || items[0].Text != rows[0].Text {
		t.Fatal(items)
	}
}
