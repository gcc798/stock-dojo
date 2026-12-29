// Package knowledge 提供本地多来源知识库的数据模型、跨来源专题匹配、教学卡片校验与条件对照逻辑。
package knowledge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrMissing 表示当前版本没有该原段。
var ErrMissing = errors.New("原段不存在")

// Catalog 将目录卡和按题补充的知识点保存在同一个证据模型中。
type Catalog struct {
	Cards       []Card          // 已核验的主题教学卡片列表
	Supplements []TeachingPoint // 按关键词动态补入的核验要点列表
}

// TeachingPoint 是经整理的教学陈述及其原段依据。补充要点可按关键词生效。
type TeachingPoint struct {
	Label    string        // 要点分类标签（如定义、前提、反例）
	Text     string        // 提炼后的核验要点正文
	Keywords []string      // 触发补充要点注入的关键词列表
	Evidence []EvidenceRef // 支撑该要点的原文证据引用列表
}

// EvidenceRef 定位到特定修订中的原段。QuoteOnly 表示模型只接收核对过的摘录。
type EvidenceRef struct {
	PassageID      string `json:"passage_id"`      // 知识片段唯一标识（格式 docID:序号）
	SourceRevision string `json:"source_revision"` // 原稿校验版本（SHA256 摘要）
	Quote          string `json:"quote"`           // 原段中已人工核对的精确引文短句
	QuoteOnly      bool   `json:"quote_only"`      // 为 true 时仅向模型暴露 Quote，避免转写歧义
}

// Card 汇总同一课程的教学知识点与练习。
type Card struct {
	ID             string          // 卡片唯一标识
	Name           string          // 卡片主题名称
	Module         string          // 所属体系模块名称
	Exercise       string          // 配套思考题或复盘练习题干
	ExerciseAnswer string          // 练习参考思路或答案要点
	Keywords       []string        // 命中本卡片的同义词与触发词
	Unknown        []string        // 明确未涵盖或无固定数值的边界声明
	Points         []TeachingPoint // 卡片包含的核心核验要点列表
}

// CourseID 返回卡片证据所属的课程。启动时已经检查卡片内的证据同课。
func (c Card) CourseID() string {
	id, _, _ := strings.Cut(c.Points[0].Evidence[0].PassageID, ":")
	return id
}

// DisplayPoints 适配网页和已保存对话的四元组响应格式。
func (c Card) DisplayPoints() [][4]string {
	var result [][4]string
	for _, point := range c.Points {
		evidence := point.Evidence[0]
		result = append(result, [4]string{point.Label, point.Text, evidence.PassageID, evidence.Quote})
	}
	return result
}

// Source 保留知识片段定位、所属大师、来源类型与未改写的原文。
type Source struct {
	ID         string // 知识片段唯一标识（如 docID:序号）
	Title      string // 所属文档或来源标题
	Marker     string // 时间戳、章节号或段落定位标记
	Text       string // 未改写的原始知识文本（前端展示与校验用）
	Line       int    // 片段在原文档中的起始行号
	MasterID   string `json:"MasterID,omitempty"`   // 所属大师知识库标识（默认 laiquyouxin）
	SourceType string `json:"SourceType,omitempty"` // 来源类型（如 transcript / article / review / note）
	Clean      string `json:"-"`                    // 去除口水词后的清洗正文（供检索与模型阅读，不对外序列化）
	Revision   string `json:"-"`                    // 对应原稿的校验版本（不对外序列化）
}

// Repository 按原段标识查询或按相关性搜索本地课程。
type Repository interface {
	Lookup(context.Context, string) (Source, error)
	Search(context.Context, string) ([]Source, error)
	SearchCourse(context.Context, string, string) ([]Source, error)
}

// MasterRepository 扩展支持按大师知识库严格隔离检索，避免不同流派观点互相串味。
type MasterRepository interface {
	Repository
	SearchForMaster(ctx context.Context, masterID, q string) ([]Source, error)
	SearchCourseForMaster(ctx context.Context, masterID, q, course string) ([]Source, error)
}

// Answer 分开呈现答复正文、参考依据及可选的客观盘面快照。
type Answer struct {
	Topic   string      // 命中的主专题或卡片 ID
	Title   string      // 本轮回答标题（用于会话摘要与卡片抬头）
	Message string      // 第一人称答复正文（支持 Markdown）
	Points  [][4]string // 结构化要点四元组（标签、正文、片段 ID、引文）
	Sources []Source    // 本轮参考的知识原文依据列表
	Market  any         `json:"Market,omitempty"` // 可选的个股客观盘面快照（供前端折叠展示）
}

// Check 拒绝缺失引文、跨课引用及没有依据的卡片。
func Check(c Card, rows map[string]Source) error {
	if len(c.Points) == 0 || len(c.Points[0].Evidence) == 0 {
		return fmt.Errorf("空卡片 %s", c.ID)
	}
	for _, point := range c.Points {
		if err := point.Check(c.CourseID(), rows); err != nil {
			return fmt.Errorf("卡片 %s: %w", c.ID, err)
		}
	}
	return nil
}

// Check 核对教学陈述的原段、引文和已加载语料修订。
func (point TeachingPoint) Check(course string, rows map[string]Source) error {
	if point.Label == "" || point.Text == "" || len(point.Evidence) == 0 {
		return fmt.Errorf("教学要点缺少内容或证据")
	}
	for _, ref := range point.Evidence {
		row := rows[ref.PassageID]
		if course != "" && !strings.HasPrefix(ref.PassageID, course+":") ||
			ref.Quote == "" || !strings.Contains(row.Text, ref.Quote) ||
			row.Revision != "" && row.Revision != ref.SourceRevision {
			return fmt.Errorf("教学要点的原段或修订不匹配 %s", ref.PassageID)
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
	a := Answer{Topic: card.ID, Title: card.Name, Points: card.DisplayPoints()}
	seen := map[string]Source{}
	for _, point := range card.Points {
		for _, ref := range point.Evidence {
			if _, ok := seen[ref.PassageID]; ok {
				continue
			}
			row, err := repo.Lookup(ctx, ref.PassageID)
			if err != nil {
				return Answer{}, err
			}
			seen[ref.PassageID] = row
			a.Sources = append(a.Sources, row)
		}
	}
	if err := Check(*card, seen); err != nil {
		return Answer{}, err
	}
	if PracticeRequested(q) && card.Exercise != "" {
		a.Message = card.Exercise
		a.Points = nil
	} else if previous == card.ID {
		var focused [][4]string
		for _, point := range a.Points {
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
