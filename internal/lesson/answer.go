// Package lesson 只展示通过来源检查的教学卡，检索结果不自动转为课程规则。
package lesson

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrMissing 表示当前版本没有该原段。
var ErrMissing = errors.New("原段不存在")

// Card 保存单课知识点，四元组依次为角色、解释、段号、逐字引文。
type Card struct {
	ID, Name, Module, Exercise string
	ExerciseAnswer             string
	Keywords, Unknown          []string
	Points                     [][4]string
}

// Source 保留原段定位与未改写的正文。
type Source struct {
	ID, Title, Marker, Text string
	Line                    int
}

// Repository 按原段标识查询或按相关性搜索本地课程。
type Repository interface {
	Lookup(context.Context, string) (Source, error)
	Search(context.Context, string) ([]Source, error)
}

// Answer 分开呈现教学结论、边界提示及检索线索。
type Answer struct {
	Topic, Title, Message string
	Points                [][4]string
	Sources               []Source
}

// Check 拒绝缺失引文、跨课引用及没有依据的知识点。
func Check(c Card, rows map[string]Source) error {
	if len(c.Points) == 0 {
		return fmt.Errorf("空卡片 %s", c.ID)
	}
	course, _, _ := strings.Cut(c.Points[0][2], ":")
	for _, p := range c.Points {
		if course == "" || !strings.HasPrefix(p[2], course+":") || p[0] == "" || p[1] == "" || p[3] == "" || !strings.Contains(rows[p[2]].Text, p[3]) {
			return fmt.Errorf("卡片 %s 引文不匹配 %s", c.ID, p[2])
		}
	}
	return nil
}
func contains(q string, words ...string) bool {
	for _, w := range words {
		if strings.Contains(q, w) {
			return true
		}
	}
	return false
}

// Boundary 在检索前拦截缺数据和未定义的数值，不附加其他课的买卖规则。
func Boundary(q string) string {
	switch {
	case contains(q, "止损", "止盈", "仓位", "百分比", "保证收益", "稳赚", "目标价", "几个点", "涨多少", "必涨", "固定比例"):
		return "当前教学卡没有可验证的统一数值或收益承诺，无法据此给出该结论。"
	case contains(q, "简称", "今天", "现在", "持仓", "实时", "能买吗", "能买入", "可以买", "该买", "该卖", "这只", "个股", "明天", "买不买", "卖不卖"):
		return "仅凭这条消息无法确认个股是否满足条件。请打开「条件对照」，填写日期和时点、盘口数据、市场环境及持仓状态。"
	}
	return ""
}

// Match 优先选择明确主题，只有简短追问才能沿用上次课程。
func Match(cards []Card, q, previous string) *Card {
	var match *Card
	best := 0
	for i, c := range cards {
		for _, word := range append([]string{c.Name}, c.Keywords...) {
			if n := utf8.RuneCountInString(word); n > best && strings.Contains(q, word) {
				match = &cards[i]
				best = n
			}
		}
	}
	if match == nil && utf8.RuneCountInString(q) <= 15 && contains(q, "举例", "然后呢", "条件呢", "它的", "前提", "例外", "再讲", "风险呢", "失效", "练习", "详细", "这个呢", "反例", "为什么呢") {
		for i, c := range cards {
			if c.ID == previous {
				return &cards[i]
			}
		}
	}
	return match
}

// Ask 仅用卡片内的固定解释作答，未知主题返回原文供阅读。
func Ask(ctx context.Context, repo Repository, cards []Card, q, previous string) (Answer, error) {
	if message := Boundary(q); message != "" {
		return Answer{Title: "资料不足", Message: message}, nil
	}
	card := Match(cards, q, previous)
	if card == nil {
		rows, err := repo.Search(ctx, q)
		message := "没有匹配的教学卡。以下是关键词相关原文，供你核对。"
		if len(rows) == 0 {
			message = "没有找到相关课程依据，请换一个课程术语。"
		}
		return Answer{Title: "查找课程原文", Message: message, Sources: rows[:min(3, len(rows))]}, err
	}
	return CardAnswer(ctx, repo, card, q, previous)
}

// CardAnswer 装载已匹配教学卡的解释，重新校验当前版本的原段和引文。
func CardAnswer(ctx context.Context, repo Repository, card *Card, q, previous string) (Answer, error) {
	a := Answer{Topic: card.ID, Title: card.Name, Points: card.Points}
	seen := map[string]Source{}
	for _, p := range card.Points {
		if _, ok := seen[p[2]]; ok {
			continue
		}
		r, err := repo.Lookup(ctx, p[2])
		if err != nil {
			return Answer{}, err
		}
		seen[p[2]] = r
		a.Sources = append(a.Sources, r)
	}
	if err := Check(*card, seen); err != nil {
		return Answer{}, err
	}
	if PracticeRequested(q) && card.Exercise != "" {
		a.Message = card.Exercise
		a.Points = nil
	} else if previous == card.ID {
		var focused [][4]string
		for _, point := range card.Points {
			if strings.Contains(q, point[0]) {
				focused = append(focused, point)
			}
		}
		if len(focused) > 0 {
			a.Points = focused
		}
	}
	return a, nil
}
