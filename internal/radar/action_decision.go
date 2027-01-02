package radar

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/infra"
)

// actionDecisionTokenBudget 盘中单股操作指示决策的输出 Token 上限。
const actionDecisionTokenBudget = 800

// ActionDecisionInput 封装盘中哨兵命中后传递给大师决策的实时个股与持仓上下文。
type ActionDecisionInput struct {
	TradeDate       string  // 当前交易日 YYYY-MM-DD
	Code            string  // 6 位 A 股代码
	Name            string  // 股票简称
	Price           float64 // 最新成交价（元）
	PrevClose       float64 // 昨收价（元）
	PctChg          float64 // 当日涨跌幅（%）
	DayHigh         float64 // 盘中观察到的最高价（元）
	PullbackPct     float64 // 较日内高点回撤幅度（%）
	IsHolding       bool    // 当前是否持仓
	CostPrice       float64 // 持仓成本价（元）
	ProfitPct       float64 // 当前持仓盈亏幅度（%）
	TotalLots       int     // 持仓总手数
	AvailableLots   int     // T+1 今日可卖手数
	EntryNote       string  // 用户记录的入场逻辑或防守位备注
	TriggerKind     string  // 命中的哨兵类型（stop_loss/take_profit/pullback/broken_limit/sharp_drop/breakout）
	TriggerSummary  string  // 规则哨兵触发说明
	MarketNoBuyMode bool    // 大盘当前是否处于禁止开新仓的观望模式
	MarketSummary   string  // 最近一次大盘定调摘要
	SnapshotStale   bool    // 大盘/行情上下文是否已过期
}

// ActionDecision 表示经过大师研判与 Go 硬约束护栏校验后的可执行操作指示。
type ActionDecision struct {
	Action       string  `json:"action"`                  // BUILD / ADD / REDUCE / CLEAR / HOLD_ALERT / HOLD
	SuggestedPct string  `json:"suggested_pct,omitempty"` // 建议仓位调整说明（如“减仓 1/2”或“清仓”）
	DefensePrice float64 `json:"defense_price,omitempty"` // 参考防守价位（元）
	Reason       string  `json:"reason"`                  // 核心操作依据
	RiskNote     string  `json:"risk_note,omitempty"`     // 关键风险提示
	GuardStatus  string  `json:"guard_status"`            // passed / downgraded / blocked
	GuardReason  string  `json:"guard_reason,omitempty"`  // 护栏降级或拦截原因
	Fallback     bool    `json:"fallback,omitempty"`      // 是否由确定性规则兜底生成
}

// DecideStockAction 对哨兵命中的标的执行轻量大师研判，并在返回前强制执行 T+1 与大盘护栏校验。
func (s *Service) DecideStockAction(ctx context.Context, masterID string, in ActionDecisionInput) (*ActionDecision, error) {
	if strings.TrimSpace(in.Code) == "" || in.Price <= 0 {
		return nil, errors.New("缺少有效的标的或现价")
	}
	master := s.Masters.Resolve(masterID)
	decision := buildFallbackStockAction(in)

	// 1：模型可用且未冷却时，请求轻量结构化决策以细化仓位与理由。
	canCallModel := !(s.Inference.Provider == "deepseek" && strings.TrimSpace(s.Inference.APIKey) == "") &&
		(s.ModelBreaker == nil || !s.ModelCoolingDown(time.Now()))
	if canCallModel {
		var finish func(bool, time.Duration)
		var breakerErr error
		if s.ModelBreaker != nil {
			finish, breakerErr = s.ModelBreaker.Begin(time.Now())
		}
		if breakerErr == nil {
			sysPrompt, userPrompt := buildActionDecisionPrompts(master.Name, in)
			var llmResp struct {
				Action       string  `json:"action"`
				SuggestedPct string  `json:"suggested_pct"`
				DefensePrice float64 `json:"defense_price"`
				Reason       string  `json:"reason"`
				RiskNote     string  `json:"risk_note"`
			}
			llmCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, _, _, err := s.Inference.CompleteJSONDetailed(llmCtx, sysPrompt, userPrompt, actionDecisionTokenBudget, false, &llmResp)
			cancel()
			normalized := normalizeAction(llmResp.Action)
			if err == nil && (normalized == "" || strings.TrimSpace(llmResp.Reason) == "") {
				err = errors.New("个股操作决策返回无效动作或空理由")
			}
			if finish != nil {
				finish(infra.ClassifyDependencyFailure(err))
			}
			if err == nil {
				decision.Action = normalized
				if strings.TrimSpace(llmResp.SuggestedPct) != "" {
					decision.SuggestedPct = strings.TrimSpace(llmResp.SuggestedPct)
				}
				if llmResp.DefensePrice > 0 {
					decision.DefensePrice = llmResp.DefensePrice
				}
				decision.Reason = strings.TrimSpace(llmResp.Reason)
				if strings.TrimSpace(llmResp.RiskNote) != "" {
					decision.RiskNote = strings.TrimSpace(llmResp.RiskNote)
				}
				decision.Fallback = false
			}
		}
	}

	// 2：强制执行 Go 硬约束护栏，绝不把交易底线交给模型。
	ApplyActionGuards(in, decision)
	return decision, nil
}

// ApplyActionGuards 强制校验 T+1 可用仓位、持仓一致性与大盘观望护栏。
func ApplyActionGuards(in ActionDecisionInput, d *ActionDecision) {
	if d == nil {
		return
	}
	d.GuardStatus = "passed"
	d.GuardReason = ""

	// 1：未持仓标的不得发出减仓/清仓指令。
	if !in.IsHolding && (d.Action == "REDUCE" || d.Action == "CLEAR") {
		d.Action = "HOLD_ALERT"
		d.GuardStatus = "downgraded"
		d.GuardReason = "标的当前未持仓，减仓/清仓指令已降级为观察预警"
		return
	}

	// 2：T+1 硬约束——今日新买锁仓（有总手数但可用手数为 0）不可卖出，转为风控预警。
	if in.IsHolding && in.TotalLots > 0 && in.AvailableLots <= 0 && (d.Action == "REDUCE" || d.Action == "CLEAR") {
		d.Action = "HOLD_ALERT"
		d.SuggestedPct = "今日 T+1 锁仓不可卖，次日开盘按防守位处理"
		d.GuardStatus = "downgraded"
		d.GuardReason = "T+1 可用仓位为 0，今日无法卖出，已降级为风控预警"
		return
	}

	// 3：大盘观望模式或行情过期时，严格拦截建仓/加仓，但放行减仓/清仓风控指令。
	if (in.MarketNoBuyMode || in.SnapshotStale) && (d.Action == "BUILD" || d.Action == "ADD") {
		d.GuardStatus = "blocked"
		if in.SnapshotStale {
			d.GuardReason = "行情快照已过期，拦截建仓/加仓指令"
		} else {
			d.GuardReason = "大盘处于观望模式，拦截建仓/加仓指令"
		}
	}
}

func buildActionDecisionPrompts(masterName string, in ActionDecisionInput) (string, string) {
	sys := fmt.Sprintf(`你是实战交易导师「%s」。当前盘中规则哨兵触发了一只标的的异动，请给出明确、克制、可执行的操作指示。
规则：
1. action 必须为以下枚举之一：BUILD（未持仓建议建仓）、ADD（持仓建议加仓）、REDUCE（持仓建议减仓）、CLEAR（持仓建议清仓）、HOLD_ALERT（风控提醒但不立即买卖）、HOLD（无需操作）。
2. 若持仓可用手数为 0（T+1 锁仓），不得要求今日卖出，应给 HOLD_ALERT 并给出明日开盘预案。
3. 严禁虚构未提供的数据；仅返回合法 JSON：{"action":"REDUCE","suggested_pct":"减仓1/2","defense_price":12.50,"reason":"50字内核心依据","risk_note":"30字内核心风险"}`, masterName)

	role := "重点观察（未持仓）"
	if in.IsHolding {
		role = fmt.Sprintf("已持仓（总 %d 手，今日可卖 %d 手，成本 %.2f，浮盈 %+.2f%%）",
			in.TotalLots, in.AvailableLots, in.CostPrice, in.ProfitPct)
	}
	user := fmt.Sprintf(
		"交易日：%s\n标的：%s %s\n状态：%s\n现价：%.2f（当日 %+.2f%%，日内高点 %.2f，距高点回撤 %.2f%%）\n触发哨兵：%s（%s）\n用户备注：%s\n大盘环境：%s（观望模式=%v）",
		in.TradeDate, in.Code, in.Name, role,
		in.Price, in.PctChg, in.DayHigh, in.PullbackPct,
		in.TriggerKind, in.TriggerSummary, in.EntryNote,
		in.MarketSummary, in.MarketNoBuyMode,
	)
	return sys, user
}

func buildFallbackStockAction(in ActionDecisionInput) *ActionDecision {
	switch in.TriggerKind {
	case "stop_loss":
		return &ActionDecision{
			Action:       "CLEAR",
			SuggestedPct: "建议清仓止损",
			DefensePrice: in.Price,
			Reason:       in.TriggerSummary + "，触及纪律止损红线",
			RiskNote:     "防情绪化扛单导致亏损扩大",
			Fallback:     true,
		}
	case "broken_limit", "pullback", "sharp_drop":
		return &ActionDecision{
			Action:       "REDUCE",
			SuggestedPct: "建议减仓 1/2 锁定防守",
			DefensePrice: in.Price,
			Reason:       in.TriggerSummary + "，盘口承接走弱需优先控仓",
			RiskNote:     "若反抽无法站回均线考虑进一步兑现",
			Fallback:     true,
		}
	case "take_profit":
		return &ActionDecision{
			Action:       "REDUCE",
			SuggestedPct: "建议分批止盈 1/3 至 1/2",
			DefensePrice: in.Price * 0.98,
			Reason:       in.TriggerSummary + "，落袋部分利润降低回撤风险",
			RiskNote:     "剩余仓位可抬高移动止盈位观察",
			Fallback:     true,
		}
	case "breakout":
		return &ActionDecision{
			Action:       "BUILD",
			SuggestedPct: "轻仓试错（不超过计划仓位 1/2）",
			DefensePrice: in.Price * 0.97,
			Reason:       in.TriggerSummary + "，量价转强具备观察建仓条件",
			RiskNote:     "严禁偏离均线过远盲目追高",
			Fallback:     true,
		}
	default:
		return &ActionDecision{
			Action:   "HOLD_ALERT",
			Reason:   in.TriggerSummary,
			RiskNote: "继续观察盘口承接变化",
			Fallback: true,
		}
	}
}

func normalizeAction(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "BUILD", "ADD", "REDUCE", "CLEAR", "HOLD_ALERT", "HOLD":
		return strings.ToUpper(strings.TrimSpace(raw))
	default:
		return ""
	}
}
