package knowledge

import (
	"strings"
	"testing"
)

func TestCourseReferenceRecognizesDateAfterTitle(t *testing.T) {
	title, date := CourseReference("《样本甲》7月4日那篇里讲了什么？")
	if title != "样本甲" || date != "7月4日" {
		t.Fatalf("没有识别标题后的日期：%q %q", title, date)
	}
	_, date = CourseReference("《样本甲》讲到7月4日发生了什么？")
	if date != "" {
		t.Fatal("把案例日期误作文档日期")
	}
}

func TestCourseSearchTextRemovesOnlyRoutingFields(t *testing.T) {
	got := CourseSearchText("《复盘示例》7月4日那篇提到，如何看7月5日的变化？")
	if strings.Contains(got, "复盘示例") || strings.Contains(got, "7月4日") || !strings.Contains(got, "7月5日") {
		t.Fatalf("未分离用于路由的日期与实际询问的日期：%q", got)
	}
}

func TestPracticeRequested(t *testing.T) {
	if !PracticeRequested("给我出一道判断题练习一下") {
		t.Fatal("未识别出题练习请求")
	}
	if PracticeRequested("昨天做练习时碰到一个疑问，能解释吗？") {
		t.Fatal("把回顾已有练习误判为出题请求")
	}
}
