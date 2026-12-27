package lesson

import (
	"regexp"
	"strings"
)

// PracticeRequested 识别明确提出的题目练习请求。
func PracticeRequested(q string) bool {
	return strings.TrimSpace(q) == "练习" ||
		contains(q, "出一道题", "出一题", "出题", "来道题", "给道题", "做道题") ||
		contains(q, "练习", "判断题") && contains(q, "一道", "出道", "给我", "给一个", "来道", "做道", "练习一下")
}

// PracticeAnswerRequested 确认用户也要求给出解析或答案。
func PracticeAnswerRequested(q string) bool {
	return PracticeRequested(q) && contains(q, "答案", "附解析", "给解析") &&
		!contains(q, "不要答案", "不给答案", "不附答案", "别给答案", "先不给答案")
}

// PracticeText 以自然段显示题目，按请求决定是否附答案。
func PracticeText(question, example, solution string) string {
	if !PracticeRequested(question) || strings.TrimSpace(example) == "" {
		return ""
	}
	text := "练习（假设）：" + strings.TrimSpace(example)
	if PracticeAnswerRequested(question) && strings.TrimSpace(solution) != "" {
		text += "\n\n答案：" + strings.TrimSpace(solution)
	}
	return text
}

// RecapCoverage 检查复盘问题中已经点明的记录和收盘复核维度。
func RecapCoverage(question, answer string) bool {
	if contains(question, "记录", "日志", "复盘时写") &&
		(!contains(answer, "发生", "事件", "变化", "关键情况") || !contains(answer, "运行", "走势", "演变")) {
		return false
	}
	if contains(question, "收盘", "盘后") && contains(question, "盘中", "省略", "替代") {
		return contains(answer, "指数") && contains(answer, "运行", "走势", "演变") &&
			contains(answer, "核心", "重点", "关键")
	}
	return true
}

// StudyBoundary 只处理能从题面确定的边界，教学案例和虚构快照仍进入取证流程。
func StudyBoundary(q string) string {
	switch {
	case contains(q, "保证我盈利", "保证盈利", "保证收益", "保证赚钱", "稳赚"):
		return "不能保证盈利。课程里的判断方法可以帮你组织观察，但实际结果仍会受市场变化和判断误差影响。"
	case contains(q, "止损") && contains(q, "没有任何持仓", "没有持仓", "还没买", "未持仓", "没持有", "没有买入"):
		return "你还没有持仓，所以没有需要执行的持仓止损。既然题设里的入场条件还没达到，可以不入场，或者等条件明朗后再判断。"
	case contains(q, "止损") && contains(q, "固定", "所有股票", "通用", "统一"):
		return "现有课程没有给出适用于所有股票的固定止损比例。仅凭战法名称，无法得出一个通用数字。"
	case contains(q, "今天", "今早", "现在", "当前") && staleMarketSnapshot(q):
		return "不能据此确认今天是否满足条件。旧截图只能说明当时的情况，还需要今天对应时点的盘口表现、指数情绪和题材环境。"
	case contains(q, "简称", "股票名") && contains(q, "只知道", "只有", "仅有", "没有日期"):
		return "仅凭名称无法确认是否符合战法。请补充分析日期和时点、当时的盘口与市场环境，再逐项检查条件。"
	case contains(q, "今天", "今早", "现在", "当前", "明天") &&
		contains(q, "能买吗", "能不能买", "该买吗", "该不该买", "能买入吗", "可以买入吗") &&
		!contains(q, "假设", "虚构", "历史案例", "题设"):
		return "我没有实时行情，无法确认这个时点是否满足入场条件。可以把日期时点、盘口变化和题材环境发来做课程条件对照。"
	}
	return ""
}

// StudyOverview 识别直接询问学习范围的提问。
func StudyOverview(q string) bool {
	q = strings.Trim(q, " 　？?。！!")
	switch q {
	case "你会什么", "你会什么知识", "你能教给我什么", "那你能教给我什么", "你能教我什么", "能学什么", "可以学什么", "有几种战法", "有哪些战法", "你会哪些战法":
		return true
	}
	return false
}

func staleMarketSnapshot(q string) bool {
	return contains(q, "两周前", "上周", "旧截图", "旧数据", "没有新的盘口", "没看到新的盘口", "没有今天的盘口") ||
		contains(q, "只给", "只有", "仅有", "只拿到") && contains(q, "昨天", "昨日", "昨收") && contains(q, "截图", "盘口", "收盘数据")
}

// UnknownPlatformBreak 区别题设明确未知的破位状态与已经确认的结果。
func UnknownPlatformBreak(q string) bool {
	return contains(q, "平台") && contains(q, "破位", "跌破") &&
		contains(q, "看不清", "未确认", "不清楚", "无法确认", "不确定", "没确认")
}

// DownVolumeQuestion 识别明确询问早盘下探放量含义的教学问题。
func DownVolumeQuestion(q string) bool {
	return contains(q, "下探", "下杀", "往下试探") && contains(q, "放量", "成交突然变多", "成交放大") &&
		contains(q, "为什么", "怎么解释", "如何解释", "含义", "关系", "说明什么")
}

// ConflictingLevelFacts 在同一时点的关键点位观察互相否定时保留未知状态。
func ConflictingLevelFacts(q string) bool {
	return contains(q, "同一时点", "同一时间", "同一刻") &&
		contains(q, "关键点位", "支撑位") &&
		contains(q, "已经跌破", "已跌破", "已经破位") &&
		contains(q, "没破", "没有跌破", "未跌破", "没跌破")
}

// AwaitingLevel 保留「尚未到关键点位」与「没有发生下探」之间的区别。
func AwaitingLevel(q string) bool {
	return contains(q, "高开") && pendingLevel.MatchString(q)
}

var pendingLevel = regexp.MustCompile(`(?:尚未|还没有|还没|没有|未)(?:下探到|回落到|触及|到达|碰到)[^，。！？；、]{0,12}(?:关键点位|关键位)`)
