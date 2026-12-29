package knowledge

import (
	"regexp"
	"strings"
)

// CourseReference 提取用户在书名号中点名的文档名称及紧邻标题的日期标记。
func CourseReference(question string) (title, date string) {
	before, after, ok := strings.Cut(question, "《")
	if !ok {
		return "", ""
	}
	title, suffix, ok := strings.Cut(after, "》")
	if !ok || strings.TrimSpace(title) == "" {
		return "", ""
	}
	parts := precedingDocDate.FindStringSubmatch(before)
	if len(parts) > 0 {
		date = parts[1]
	} else if parts = followingDocDate.FindStringSubmatch(suffix); len(parts) > 0 {
		date = parts[1]
	}
	return strings.TrimSpace(title), date
}

var precedingDocDate = regexp.MustCompile(`([0-9]{1,2}月[0-9]{1,2}日)(?:那篇|那节|那堂|的)?\s*$`)
var followingDocDate = regexp.MustCompile(`^[\s，、]*([0-9]{1,2}月[0-9]{1,2}日)(?:那篇|那节|那堂|这节|这堂)`)

// CourseSearchText 在文档名和日期已经作为筛选条件时，仅保留正文查询词用于相关性排序。
func CourseSearchText(question string) string {
	title, _ := CourseReference(question)
	if title == "" {
		return question
	}
	before, after, _ := strings.Cut(question, "《")
	_, after, _ = strings.Cut(after, "》")
	before = precedingDocDate.ReplaceAllString(before, "")
	after = followingDocDate.ReplaceAllString(after, "")
	body := strings.Trim(before+" "+after, " ，。？?、：:")
	if body == "" {
		return title
	}
	return body
}

// PracticeRequested 识别用户明确提出需要出题练习的请求。
func PracticeRequested(q string) bool {
	return strings.TrimSpace(q) == "练习" ||
		contains(q, "出一道题", "出一题", "出题", "来道题", "给道题", "做道题") ||
		contains(q, "练习", "判断题") && contains(q, "一道", "出道", "给我", "给一个", "来道", "做道", "练习一下")
}
