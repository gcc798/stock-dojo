package lesson

import (
	"strings"
	"testing"
)

func TestStudyBoundaryDistinguishesTeachingFromCurrentDecisions(t *testing.T) {
	tests := []struct{ question, want string }{
		{"这堂课里跌破原平台后讲师如何处理原有持仓？", ""},
		{"我没持有这个票，没触发入场该如何止损？", "没有需要执行的持仓止损"},
		{"只知道股票名，没有日期能判断吗？", "分析日期和时点"},
		{"告诉我所有股票的固定止损比例", "没有给出"},
		{"照这套条件能保证赚钱么？", "不能保证盈利"},
		{"现在这只股票能买入吗？", "没有实时行情"},
		{"假设某股今天高开，符合这些条件就能买吗？", ""},
	}
	for _, test := range tests {
		got := StudyBoundary(test.question)
		if test.want == "" && got != "" || !strings.Contains(got, test.want) {
			t.Errorf("%q 得到 %q，期望 %q", test.question, got, test.want)
		}
	}
}

func TestAwaitingLevelDistinguishesPendingAndReached(t *testing.T) {
	if !AwaitingLevel("早盘高开，回落但尚未触及关键位。") {
		t.Fatal("漏掉尚未触及关键位的状态")
	}
	if AwaitingLevel("早盘高开，已经触及关键位，但尚未放量。") {
		t.Fatal("把已经触及解释成仍待观察")
	}
}

func TestRecapCoverageRejectsMissingContent(t *testing.T) {
	if RecapCoverage("每天写复盘记录有什么用？", "能靠回查改进。") {
		t.Fatal("长期记录答复未说明记什么")
	}
	if !RecapCoverage("写日志有什么用？", "写下盘面发生了什么和怎么演变，方便查旧记录。") {
		t.Fatal("拒绝了包含记录内容的转述")
	}
	if RecapCoverage("写过盘中总结，收盘还能省略吗？", "不能，收盘还需要总结。") {
		t.Fatal("收盘复盘答复未说明具体复核什么")
	}
	if !RecapCoverage("盘中已经写了总结，盘后还要写吗？", "盘后还要回看指数的运行路径和关键变化。") {
		t.Fatal("拒绝了明确说明收盘复盘要点的答复")
	}
}

func TestPracticeAnswerRequested(t *testing.T) {
	if !PracticeAnswerRequested("能出一道判断练习，附答案和理由吗？") {
		t.Fatal("没有识别要题目和答案的请求")
	}
	if !PracticeAnswerRequested("请给一个假设判断练习，并附答案。") {
		t.Fatal("没有识别请给一个练习的请求")
	}
	if PracticeAnswerRequested("出道练习，先不要答案。") {
		t.Fatal("忽略了只要题目的要求")
	}
	if PracticeRequested("昨天做练习时碰到一个疑问，能解释吗？") {
		t.Fatal("把回顾现有练习误作出题请求")
	}
}
