package main

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gpjjv2/internal/lesson"
	"gpjjv2/internal/retrieval"
)

// studyQuestion 先处理明确边界，再完成检索、单课取证和生成复核。
func studyQuestion(c *gin.Context, db lesson.Repository, encoder *retrieval.Encoder, question, previous string, card *lesson.Card, inference retrieval.Inference) (lesson.Answer, error) {
	// 1：能从题面确定的边界直接解释，不向模型发送无关课程。
	if message := lesson.StudyBoundary(question); message != "" {
		c.Header("X-Study-Result", "boundary")
		return lesson.Answer{Title: "课程讲解", Message: message}, nil
	}

	// 2：自然问答走现有混合检索；已知课使用核对过的同课教学要点。
	ctx := c.Request.Context()
	query := question
	if card != nil && utf8.RuneCountInString(card.Name+" "+question) <= 500 {
		query = card.Name + " " + question
	}
	rows, notice, err := retrieval.Search(ctx, db, encoder, query)
	if err != nil {
		return lesson.Answer{}, err
	}
	if strings.HasPrefix(notice, "本地混合检索") {
		c.Header("X-Study-Retrieval", "hybrid")
	} else {
		c.Header("X-Study-Retrieval", "lexical")
	}
	var fallback lesson.Answer
	if card != nil {
		fallback, err = lesson.CardAnswer(ctx, db, card, question, previous)
		if err != nil {
			return lesson.Answer{}, err
		}
		// Jina 和关键词排序优先，其余必要的已核验要点由教学卡补足。
		var ranked []lesson.Source
		for _, candidate := range rows {
			if slices.ContainsFunc(fallback.Sources, func(row lesson.Source) bool { return row.ID == candidate.ID }) {
				ranked = append(ranked, candidate)
			}
		}
		for _, row := range fallback.Sources {
			if !slices.ContainsFunc(ranked, func(seen lesson.Source) bool { return seen.ID == row.ID }) {
				ranked = append(ranked, row)
			}
		}
		rows = ranked
	}

	// 3：只展示通过复核的自然答案；已知课可回退到证据已校验的教学解释。
	scoped := retrieval.CourseScope(rows, card)
	var ids []string
	for _, row := range scoped {
		ids = append(ids, row.ID)
	}
	c.Header("X-Study-Evidence", strings.Join(ids, ","))
	if card != nil && card.ID == "trend-repair" && lesson.UnknownPlatformBreak(question) {
		c.Header("X-Study-Result", "boundary")
		return lesson.Answer{Title: "课程讲解", Topic: card.ID, Sources: fallback.Sources,
			Message: "不能把平台条件记成通过。主流题材还在，只说明题材这一项；平台是否明显跌破仍然未知。先核对平台位置和当时的走势，再判断修复逻辑是否成立。"}, nil
	}
	if card != nil && card.ID == "low-sideways" && lesson.DownVolumeQuestion(question) &&
		!strings.Contains(question, "流入") && !strings.Contains(question, "流出") {
		c.Header("X-Study-Result", "card")
		return lesson.Answer{Title: "课程讲解", Topic: card.ID, Sources: fallback.Sources,
			Message: "这个案例里，早盘下探不宜放量。成交突然变多，说明筹码正在大量交换，讲师据此认为有一部分资金并不看好。放量本身不是入场信号，仍要看下探时能否守住关键点位。"}, nil
	}
	if lesson.ConflictingLevelFacts(question) {
		c.Header("X-Study-Result", "boundary")
		return lesson.Answer{
			Title: "课程讲解", Topic: fallback.Topic, Sources: fallback.Sources,
			Message: "两份记录对同一时点是否守住关键点位的说法相反，目前不能把这个条件判定为满足。先核对两份数据的来源、时间和点位口径，确认后再做条件对照。",
		}, nil
	}
	if card != nil && card.ID == "low-sideways" && lesson.AwaitingLevel(question) {
		c.Header("X-Study-Result", "boundary")
		return lesson.Answer{
			Title: "课程讲解", Topic: fallback.Topic, Sources: fallback.Sources,
			Message: "还不能确认这个低吸信号。已知的是早盘高开，并且还没下探到关键点位。接下来要观察回落时能否守住该点位；课里还提醒，下探不宜放量。",
		}, nil
	}
	modelCtx, cancel := context.WithTimeout(ctx, retrieval.StudyTimeout)
	defer cancel()
	var usage retrieval.Usage
	calls := 0
	inference.Observe = func(u retrieval.Usage) {
		calls++
		usage.CacheHit += u.CacheHit
		usage.CacheMiss += u.CacheMiss
		usage.Output += u.Output
	}
	answer, err := inference.StudyAnswer(modelCtx, question, scoped, card)
	if calls > 0 {
		c.Header("X-Study-Cache-Hit", strconv.Itoa(usage.CacheHit))
		c.Header("X-Study-Cache-Miss", strconv.Itoa(usage.CacheMiss))
		c.Header("X-Study-Output-Tokens", strconv.Itoa(usage.Output))
		c.Header("X-Study-Billed-Calls", strconv.Itoa(calls))
	}
	if err == nil {
		c.Header("X-Study-Result", "generated")
		return answer, nil
	}
	log.Printf("课程推理 [%s]：%v", inference.Provider, err)
	if card != nil {
		c.Header("X-Study-Result", "card")
		practice := lesson.PracticeText(question, card.Exercise, card.ExerciseAnswer)
		if practice != "" && card.ExerciseAnswer != "" {
			// 已核验的练习随解释一并回退，避免漏掉用户要求的作答部分。
			var parts []string
			for _, point := range card.Points {
				parts = append(parts, point[1])
			}
			parts = append(parts, practice)
			fallback.Message = strings.Join(parts, "\n\n")
			fallback.Points = nil
		}
		if fallback.Message == "" {
			var explanations []string
			for _, point := range fallback.Points {
				explanations = append(explanations, point[1])
			}
			fallback.Message = strings.Join(explanations, "\n\n")
			fallback.Points = nil
		}
		if strings.Contains(question, "后来涨") || strings.Contains(question, "事后上涨") {
			fallback.Message = "不能从事后的上涨倒推当时符合战法。判断要回到当时能看到的市场和个股条件。\n\n" + fallback.Message
		}
		return fallback, nil
	}
	c.Header("X-Study-Result", "insufficient")
	return lesson.Answer{Title: "依据不足", Message: "我还没有找到足以回答这个问题的课程依据。你可以补充课程名称、术语，或你想问的具体情境。"}, nil
}
