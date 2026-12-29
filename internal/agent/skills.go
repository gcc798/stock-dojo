package agent

import (
	"strings"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
)

// DefaultSkills 构建标准的三类领域技能，通过工具白名单与专属思维指引实现场景解耦。
func DefaultSkills(enableMarket bool) *SkillRegistry {
	reg := NewSkillRegistry(
		Skill{
			ID:           "methodology-tutor",
			Name:         "炒股思想与战法研习",
			Description:  "讲解核心交易思想、战法前提/反例/失效条件、对比区别、学习路径与练习。",
			AlwaysActive: true,
			ToolNames:    []string{"search_knowledge", "list_knowledge_topics"},
			Instructions: strings.TrimSpace(`
- 问具体战法、概念、前提、反例或对比时，优先调用 search_knowledge 核对知识库要点与原话逻辑，融会贯通后用第一人称讲透，绝不照抄口水话或报片段编号。
- 问“你会什么”“体系怎么学”“有哪些战法”等全局导航问题时，调用 list_knowledge_topics 获取完整框架与专题目录后再规划学习顺序。
- 绝不反转已明确否定的规则（例如竞价三一不是机械要求三项全第一、早盘低吸下探不宜放量、不能从事后涨了倒推当时符合买点）。`),
		},
		Skill{
			ID:           "market-deduction",
			Name:         "口述盘面与持仓推演",
			Description:  "围绕用户口述或粘贴的大盘、题材、情绪、个股和持仓情况展开推演与追问。",
			AlwaysActive: true,
			ToolNames:    []string{"search_knowledge"},
			Instructions: strings.TrimSpace(`
- 当用户粘贴或口述一段大盘、板块、题材分化、个股或持仓情况时，先调用 search_knowledge 调取对应的交易逻辑，再按“大盘与情绪定位 → 题材与标的地位 → 情景推演与强弱观察点”展开。
- 若信息缺失关键维度（如没说大盘环境、没说是否持仓），先给出核心判断框架，再像真人老哥一样自然追问最关键的 1 到 3 个问题。
- 严格区分未持仓（看等待与触发，不谈止损）与已持仓（结合原入场逻辑与退出/破位条件分析），清晰标注哪些是我的核心逻辑、哪些是针对当下盘面的推演。`),
		},
	)

	if enableMarket {
		reg.Register(Skill{
			ID:          "stock-analysis",
			Name:        "实时与盘后个股涨跌归因",
			Description: "自动识别 A 股代码/俗称（沉淀到本地码表），拉取盘中实时或盘后多维盘面，并联动知识库拆解涨跌原因。",
			ToolNames:   []string{"resolve_stock", "fetch_stock_snapshot", "search_knowledge"},
			Match: func(question string, history []knowledge.ChatMessage) bool {
				// 有明确 6 位代码、或问句/近轮历史涉及个股涨跌分析时激活本技能。
				if market.ExtractCode(question) != "" {
					return true
				}
				if hasStockAnalysisCue(question) {
					return true
				}
				for i := len(history) - 1; i >= max(0, len(history)-4); i-- {
					if history[i].Role == "user" && (market.ExtractCode(history[i].Content) != "" || hasStockAnalysisCue(history[i].Content)) {
						return true
					}
				}
				return false
			},
			Instructions: strings.TrimSpace(`
- 当用户提到具体 A 股代码、正式简称或俗称（如“东财”“宁王”“某只票”）并询问涨跌原因、走势或怎么看时：
  1. 若还没有确认准确的 6 位代码，先调用 resolve_stock（填上你判断的 official_name 和不超过 30 字的静态 profile），核验并永久沉淀到本地码表；
  2. 拿到准确 6 位代码后，立即调用 fetch_stock_snapshot 获取盘中实时或盘后完整 5 维盘面快照（大盘指数、涨停炸板情绪、所属板块强弱、分时节奏、日 K、龙虎榜、公告新闻）；
  3. 结合快照里真实暴露的盘面特征（如炸板、冲高回落、放缩量、证券护盘、板块最弱等），调用 search_knowledge 检索最对口的来去由心逻辑；
  4. 信息齐全后直接用第一人称按四层大局观（大盘 → 情绪与连板高度 → 板块地位与催化 → 个股分时量价筹码）拆解“为什么涨/跌”和“接下来强弱分水岭看什么”。
- 严格引用快照里的客观数据与采集时点，快照标记缺失的维度严禁编造。`),
		})
	}
	return reg
}

func hasStockAnalysisCue(text string) bool {
	// 若明显在问纯抽象概念定义，不强行拉起个股技能（模型若真需要仍可在含代码时触发）。
	for _, pure := range []string{"什么是", "是什么意思", "怎么用", "什么顺序学", "六原则是什么", "六种低吸"} {
		if strings.Contains(text, pure) {
			return false
		}
	}
	for _, cue := range []string{
		"为什么涨", "为啥涨", "怎么涨", "为什么跌", "为啥跌", "怎么跌", "怎么走", "这样走",
		"大涨", "大跌", "涨停", "跌停", "炸板", "跳水", "拉升", "异动",
		"今天怎么样", "今天怎么看", "能买吗", "能不能买", "还能拿吗", "走势", "这票", "这只票", "这个票",
		"东财", "宁王", "茅台", "比亚迪", "中科", "寒武纪", "东方财富", "宁德时代", "对比",
	} {
		if strings.Contains(text, cue) {
			return true
		}
	}
	return false
}
