package radarjobs

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 主动感知与推送事件类型常量。
const (
	EventFocusBuild    = "focus_build"    // 盘中大师重评精选建仓机会
	EventHoldingAction = "holding_action" // 盘中持仓/自选异动操作指令（加仓/减仓/清仓/风控）
	EventAuctionBrief  = "auction_brief"  // 09:26 集合竞价定型预案
	EventCloseReview   = "close_review"   // 15:20 盘后复盘总结与明日计划
	EventJin10Alert    = "jin10_alert"    // 金十 7x24 突发重大事件与外围异动预警
)

// 结构化交易操作动作常量。
const (
	ActionBuild     = "BUILD"      // 建议建仓
	ActionAdd       = "ADD"        // 建议加仓
	ActionReduce    = "REDUCE"     // 建议减仓
	ActionClear     = "CLEAR"      // 建议清仓
	ActionHoldAlert = "HOLD_ALERT" // 持有观察或 T+1 锁定风控预警
	ActionBrief     = "BRIEF"      // 时段预案或事件简报
)

// 推送触达优先级常量。
const (
	PriorityP0 = "P0" // 强提醒：清仓/减仓/建仓/重大利空，即时推送
	PriorityP1 = "P1" // 锚点提醒：集合竞价预案、盘后复盘、重要金十事件
	PriorityP2 = "P2" // 静默归档：仅记录到看板信号流，不打扰飞书
)

// FeishuCardSpec 描述一张飞书交互卡片的业务字段，用于统一渲染与纯文本兜底。
type FeishuCardSpec struct {
	EventType    string   // 事件类型常量
	Action       string   // 操作动作常量
	Priority     string   // 优先级常量
	HeaderTitle  string   // 卡片顶部标题
	MetaLine     string   // 标的、价位、时点等紧凑摘要行
	BodyLines    []string // 主体 Markdown 行，逐行以换行拼接
	RiskNote     string   // 风险与护栏提示
	Footer       string   // 底部来源与时间注脚
	DashboardURL string   // 可选看板 HTTPS 跳转地址，为空时不渲染按钮
}

// BuildFeishuCard 将业务卡片描述编码为飞书通用交互卡片 JSON。
func BuildFeishuCard(spec FeishuCardSpec) (string, error) {
	var md strings.Builder
	if strings.TrimSpace(spec.MetaLine) != "" {
		md.WriteString(strings.TrimSpace(spec.MetaLine))
	}
	for _, line := range spec.BodyLines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if md.Len() > 0 {
			md.WriteString("\n")
		}
		md.WriteString(trimmed)
	}
	if strings.TrimSpace(spec.RiskNote) != "" {
		if md.Len() > 0 {
			md.WriteString("\n")
		}
		md.WriteString("**风险与护栏**：" + strings.TrimSpace(spec.RiskNote))
	}

	elements := []any{
		map[string]any{
			"tag": "div",
			"text": map[string]any{
				"tag":     "lark_md",
				"content": md.String(),
			},
		},
	}

	if strings.TrimSpace(spec.DashboardURL) != "" {
		elements = append(elements, map[string]any{
			"tag": "action",
			"actions": []any{
				map[string]any{
					"tag":  "button",
					"type": "primary",
					"text": map[string]any{
						"tag":     "plain_text",
						"content": "打开实战看板",
					},
					"url": strings.TrimSpace(spec.DashboardURL),
				},
			},
		})
	}

	if strings.TrimSpace(spec.Footer) != "" {
		elements = append(elements, map[string]any{
			"tag": "note",
			"elements": []any{
				map[string]any{
					"tag":     "plain_text",
					"content": strings.TrimSpace(spec.Footer),
				},
			},
		})
	}

	card := map[string]any{
		"config": map[string]any{
			"wide_screen_mode": true,
		},
		"header": map[string]any{
			"template": cardHeaderTemplate(spec.Action, spec.Priority),
			"title": map[string]any{
				"tag":     "plain_text",
				"content": strings.TrimSpace(spec.HeaderTitle),
			},
		},
		"elements": elements,
	}
	raw, err := json.Marshal(card)
	if err != nil {
		return "", fmt.Errorf("编码飞书卡片: %w", err)
	}
	return string(raw), nil
}

// BuildPlainFallbackMessage 生成与卡片语义一致的纯文本兜底内容。
func BuildPlainFallbackMessage(spec FeishuCardSpec) string {
	var parts []string
	if t := strings.TrimSpace(spec.HeaderTitle); t != "" {
		parts = append(parts, t)
	}
	if m := strings.TrimSpace(spec.MetaLine); m != "" {
		parts = append(parts, strings.ReplaceAll(m, "**", ""))
	}
	for _, line := range spec.BodyLines {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, strings.ReplaceAll(trimmed, "**", ""))
		}
	}
	if r := strings.TrimSpace(spec.RiskNote); r != "" {
		parts = append(parts, "风险 "+r)
	}
	if u := strings.TrimSpace(spec.DashboardURL); u != "" {
		parts = append(parts, "看板 "+u)
	}
	return strings.Join(parts, "\n")
}

func cardHeaderTemplate(action, priority string) string {
	switch action {
	case ActionClear:
		return "red"
	case ActionReduce, ActionHoldAlert:
		return "orange"
	case ActionBuild, ActionAdd:
		return "green"
	default:
		if priority == PriorityP0 {
			return "red"
		}
		return "blue"
	}
}

// ActionLabel 返回操作指令对应的中文标签，供标题与前端展示。
func ActionLabel(action string) string {
	switch action {
	case ActionBuild:
		return "建议建仓"
	case ActionAdd:
		return "建议加仓"
	case ActionReduce:
		return "建议减仓"
	case ActionClear:
		return "建议清仓"
	case ActionHoldAlert:
		return "持有风控预警"
	case ActionBrief:
		return "时段简报"
	default:
		return action
	}
}
