package retrieval

import (
	"reflect"
	"testing"

	"gpjjv2/internal/lesson"
)

func TestStudyEvidenceStaysWithinCardCourse(t *testing.T) {
	rows := []lesson.Source{
		{ID: "other:15", Text: "这里介绍另一种战法的排名。"},
		{ID: "auction:4", Text: "三项都排第一就是三一吗？不是。"},
		{ID: "auction:25", Text: "需要指数和情绪配合。"},
	}
	card := &lesson.Card{Points: [][4]string{
		{"定义", "三项同时第一不能定义三一。", "auction:4", "三项都排第一就是三一吗？不是。"},
	}}
	material := studyMaterials(rows, card)
	if len(material) != 1 || material[0].Source.ID != "auction:4" || material[0].Text != card.Points[0][1] {
		t.Fatalf("同课材料丢失否定或混入其他观点：%+v", material)
	}
	text := "不必三项同时排第一。"
	answer, err := bindStudyAnswer(studyDraft{Answer: text, Sources: []int{1, 1}}, material)
	if err != nil || answer.Message != text || !reflect.DeepEqual(answer.Sources, rows[1:2]) {
		t.Fatalf("自然解释与原段绑定错误：%+v，%v", answer, err)
	}
	if _, err := bindStudyAnswer(studyDraft{Answer: text, Sources: []int{2}}, material); err == nil {
		t.Fatal("接受了范围外的引用")
	}
}

func TestCourseScopeFiltersDifferentCourses(t *testing.T) {
	rows := []lesson.Source{{ID: "A:1"}, {ID: "AA:2"}, {ID: "A:3"}}
	got := CourseScope(rows, nil)
	if len(got) != 2 || got[1].ID != "A:3" {
		t.Fatalf("范围未按完整课程 ID 隔离：%+v", got)
	}
}

func TestAuctionDenialIsPreserved(t *testing.T) {
	for _, text := range []string{
		"需核对三项指标是否同时排第一。",
		"换手、金额和涨幅均为第一，才符合。",
	} {
		if !reversesAuctionDefinition(text) {
			t.Errorf("接受了反转定义的回答 %q", text)
		}
	}
	for _, text := range []string{
		"三项同时排第一不能直接定义三一。",
		"不要求三个指标都排第一。",
	} {
		if reversesAuctionDefinition(text) {
			t.Errorf("拒绝了正确否定的回答 %q", text)
		}
	}
}

func TestRelatedCourseParagraphsKeepTheFirstCandidatesContext(t *testing.T) {
	rows := []lesson.Source{{ID: "A:5"}, {ID: "A:37"}, {ID: "A:6"}, {ID: "B:4"}}
	got := CourseScope(rows, nil)
	if len(got) != 3 || got[1].ID != "A:6" {
		t.Fatalf("相邻原段应优先于同课的其他远处片段：%+v", got)
	}
}

func TestStudyExplanationRemovesCompetingPractice(t *testing.T) {
	text := "高低位要结合市场高度判断。\n判断练习：某个位置算高吗？\n答案：要看当时环境。"
	if got := studyExplanation(text); got != "高低位要结合市场高度判断。" {
		t.Fatalf("保留的答复为 %q", got)
	}
}
