package llm

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
)

// MentorBundle 汇总单次对话所需的跨来源专题、核验要点、参考片段与可选盘面快照。
type MentorBundle struct {
	Topics   []knowledge.Topic     // 本轮命中的跨来源专题列表
	Card     *knowledge.Card       // 命中的单篇教学卡片（可选）
	Evidence []retrieval.Evidence  // 经截断与核验标注、送入模型上下文的证据列表
	Sources  []knowledge.Source    // 对应的未改写原始知识依据（供前端折叠溯源）
	Market   *market.StockSnapshot // 可选的个股客观盘面快照
}

// PrepareMentorBundle 汇总跨课检索原段、匹配专题和单课核验要点，供第一人称导师综合思考与溯源。
func PrepareMentorBundle(
	ctx context.Context,
	db knowledge.Repository,
	rows []knowledge.Source,
	topics []knowledge.Topic,
	card *knowledge.Card,
	supplements []knowledge.TeachingPoint,
	question string,
) (MentorBundle, error) {
	bundle := MentorBundle{Topics: topics, Card: card}
	byID := make(map[string]knowledge.Source, len(rows)+8)
	var ordered []knowledge.Source
	addSource := func(src knowledge.Source) {
		if src.ID == "" {
			return
		}
		if _, seen := byID[src.ID]; seen {
			return
		}
		byID[src.ID] = src
		ordered = append(ordered, src)
	}

	// 1：优先放入跨课混合检索命中的原段，保留相关性顺序。
	for _, row := range rows {
		addSource(row)
	}

	// 2：收集匹配教学卡与补充要点的已核验说明，并补齐缺席的关键原段。
	notes := map[string][]string{}
	safeQuotes := map[string][]string{}
	addPoint := func(point knowledge.TeachingPoint) error {
		for _, ref := range point.Evidence {
			if _, ok := byID[ref.PassageID]; !ok && db != nil {
				row, err := db.Lookup(ctx, ref.PassageID)
				if err != nil {
					return fmt.Errorf("读取教学证据 %s: %w", ref.PassageID, err)
				}
				addSource(row)
			}
			notes[ref.PassageID] = append(notes[ref.PassageID], point.Text)
			if ref.QuoteOnly {
				safeQuotes[ref.PassageID] = append(safeQuotes[ref.PassageID], ref.Quote)
			}
		}
		return nil
	}
	if card != nil {
		for _, point := range card.Points {
			if err := addPoint(point); err != nil {
				return MentorBundle{}, err
			}
		}
	}
	for _, point := range supplements {
		if len(point.Evidence) == 0 {
			continue
		}
		if !slices.ContainsFunc(point.Keywords, func(kw string) bool {
			return kw != "" && strings.Contains(question, kw)
		}) {
			continue
		}
		if err := addPoint(point); err != nil {
			return MentorBundle{}, err
		}
	}

	// 3：若命中了跨课专题但原段仍较少，从最相关专题补入代表性原段，避免上下文单薄。
	if db != nil && len(ordered) < 6 {
		for _, topic := range topics {
			added := 0
			for _, pid := range topic.Passages {
				if _, ok := byID[pid]; ok {
					continue
				}
				row, err := db.Lookup(ctx, pid)
				if err != nil {
					continue
				}
				addSource(row)
				added++
				if added >= 2 || len(ordered) >= 8 {
					break
				}
			}
			if len(ordered) >= 8 {
				break
			}
		}
	}

	// 4：控制送入模型的原段总数在 8 段以内，兼顾跨课广度、响应速度与信息密度。
	const maxEvidence = 8
	if len(ordered) > maxEvidence {
		ordered = ordered[:maxEvidence]
	}
	for _, row := range ordered {
		body := retrieval.ClipPassageText(cmp.Or(row.Clean, row.Text))
		if quotes := safeQuotes[row.ID]; len(quotes) > 0 {
			body = strings.Join(quotes, "；")
		}
		text := body
		if guidance := notes[row.ID]; len(guidance) > 0 {
			text = "【已核对核心要点】" + strings.Join(guidance, "；") + "\n【原课口述】" + body
		}
		bundle.Evidence = append(bundle.Evidence, retrieval.Evidence{Source: row, Text: text})
		bundle.Sources = append(bundle.Sources, row)
	}
	return bundle, nil
}

// MentorFallback 在模型暂不可用时，基于已命中的专题或知识要点提供可读的第一人称降级答复。
func MentorFallback(bundle MentorBundle) knowledge.Answer {
	var parts []string
	parts = append(parts, "老铁，当前推理服务暂时连不上，我先按知识库里整理好的核心脉络给你列出来，你也可以点开标题旁的「参考依据」直接核对原文：")
	if len(bundle.Topics) > 0 {
		for _, topic := range bundle.Topics {
			parts = append(parts, fmt.Sprintf("**%s**：%s", topic.Name, topic.Summary))
			for _, rule := range topic.Rules {
				parts = append(parts, "- "+rule)
			}
		}
	} else if bundle.Card != nil {
		for _, pt := range bundle.Card.Points {
			parts = append(parts, fmt.Sprintf("**%s**：%s", pt.Label, pt.Text))
		}
	} else if len(bundle.Sources) == 0 {
		parts = []string{"老铁，当前推理服务暂时不可用，而且这句也没直接匹配到相关知识片段。你可以换个常见术语再试，或者稍等服务恢复后再聊。"}
	}
	return assembleMentorAnswer(strings.Join(parts, "\n\n"), bundle)
}

func assembleMentorAnswer(text string, bundle MentorBundle) knowledge.Answer {
	topicID := ""
	title := "来去由心"
	if bundle.Market != nil && bundle.Market.Stock.Name != "" {
		title = fmt.Sprintf("%s（%s）盘面拆解", bundle.Market.Stock.Name, bundle.Market.Stock.Code)
	}
	if len(bundle.Topics) > 0 {
		topicID = bundle.Topics[0].ID
		if bundle.Market == nil {
			title = bundle.Topics[0].Name
		}
	} else if bundle.Card != nil {
		topicID = bundle.Card.ID
		if bundle.Market == nil {
			title = bundle.Card.Name
		}
	}
	return knowledge.Answer{
		Topic:   topicID,
		Title:   title,
		Message: strings.TrimSpace(text),
		Sources: bundle.Sources,
		Market:  bundle.Market,
	}
}
