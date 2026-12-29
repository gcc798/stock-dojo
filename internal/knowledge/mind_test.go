package knowledge

import "testing"

func TestMatchTopicsOrdersBySpecificity(t *testing.T) {
	topics := []Topic{
		{ID: "t1", Name: "市场情绪", Category: "情绪与题材", Keywords: []string{"情绪", "强平衡"}},
		{ID: "t2", Name: "竞价三一与隔夜封单", Category: "竞价与盘口", Keywords: []string{"竞价三一", "隔夜封单", "竞价"}},
		{ID: "t3", Name: "炸板六原则", Category: "卖点量价与复盘", Keywords: []string{"炸板", "回封"}},
	}
	hits := MatchTopics(topics, "竞价三一需要看隔夜封单和市场情绪吗？", 2)
	if len(hits) != 2 || hits[0].ID != "t2" || hits[1].ID != "t1" {
		t.Fatalf("专题匹配顺序不符合预期：%+v", hits)
	}
}

func TestValidateTopicsChecksDuplicatesAndPassages(t *testing.T) {
	valid := []Topic{{ID: "a", Name: "专题甲", Summary: "总结", Passages: []string{"c1:0"}}}
	if err := ValidateTopics(valid, func(id string) bool { return id == "c1:0" }); err != nil {
		t.Fatalf("合法专题校验失败：%v", err)
	}
	if err := ValidateTopics(valid, func(string) bool { return false }); err == nil {
		t.Fatal("缺失原段应校验失败")
	}
	dup := []Topic{valid[0], valid[0]}
	if err := ValidateTopics(dup, nil); err == nil {
		t.Fatal("重复专题 ID 应校验失败")
	}
}
