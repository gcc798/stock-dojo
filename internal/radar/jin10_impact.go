package radar

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/infra"
)

// jin10ImpactTokenBudget 金十突发事件影响评估的输出 Token 上限。
const jin10ImpactTokenBudget = 700

// Jin10EventInput 封装经零 Token 规则初筛后的金十候选事件上下文。
type Jin10EventInput struct {
	Kind          string   // 事件来源：flash（快讯）/ calendar（高星财经日历）/ quote（外围剧烈波动）
	EventTime     string   // 上游发布或报价时间
	Headline      string   // 事件标题或摘要
	Detail        string   // 补充正文或数值对比
	HoldingNames  []string // 当前持仓股名称列表
	WatchNames    []string // 当前重点观察股名称列表
	DirectHolding bool     // 规则层是否已直接命中持仓股名称
}

// Jin10Impact 表示对单条金十候选事件的影响定级与应对建议。
type Jin10Impact struct {
	Relevant      bool     `json:"relevant"`                 // 是否对 A 股或当前持仓有实质影响
	Priority      string   `json:"priority"`                 // P0（直接冲击持仓/黑天鹅）/ P1（重要宏观催化）/ P2（噪音静默）
	Action        string   `json:"action"`                   // HOLD_ALERT / BRIEF
	ImpactSummary string   `json:"impact_summary"`           // 一句话影响与应对方向
	AffectedNames []string `json:"affected_names,omitempty"` // 受影响的板块或标的
	RiskNote      string   `json:"risk_note,omitempty"`      // 风险提示
	Fallback      bool     `json:"fallback,omitempty"`       // 是否由规则兜底生成
}

// EvaluateJin10Event 评估初筛命中的金十事件对 A 股与持仓的实质影响；模型不可用时降级为规则定级。
func (s *Service) EvaluateJin10Event(ctx context.Context, masterID string, in Jin10EventInput) (*Jin10Impact, error) {
	if strings.TrimSpace(in.Headline) == "" {
		return nil, errors.New("金十事件标题为空")
	}
	master := s.Masters.Resolve(masterID)
	fallback := buildFallbackJin10Impact(in)

	canCallModel := !(s.Inference.Provider == "deepseek" && strings.TrimSpace(s.Inference.APIKey) == "") &&
		(s.ModelBreaker == nil || !s.ModelCoolingDown(time.Now()))
	if !canCallModel {
		return fallback, nil
	}
	var finish func(bool, time.Duration)
	if s.ModelBreaker != nil {
		var err error
		finish, err = s.ModelBreaker.Begin(time.Now())
		if err != nil {
			return fallback, nil
		}
	}

	sys := fmt.Sprintf(`你是实战交易导师「%s」。请快速评估一条金十财经实时事件对 A 股主线及用户当前持仓的实质影响。
要求：
1. 若仅为日常噪音或对 A 股/持仓无明显催化，将 relevant 设为 false、priority 设为 "P2"。
2. 仅当直接冲击当前持仓或属于重大宏观/政策/外围黑天鹅时设为 "P0"；一般重要宏观或板块催化设为 "P1"。
3. 严禁虚构事实；仅输出合法 JSON：{"relevant":true,"priority":"P1","action":"BRIEF","impact_summary":"60字内影响与应对方向","affected_names":["板块或标的"],"risk_note":"30字内风险"}`, master.Name)
	user := fmt.Sprintf(
		"类型：%s | 时间：%s\n标题：%s\n详情：%s\n当前持仓：%s\n重点自选：%s",
		in.Kind, in.EventTime, in.Headline, in.Detail,
		strings.Join(in.HoldingNames, "、"), strings.Join(in.WatchNames, "、"),
	)
	var resp struct {
		Relevant      bool     `json:"relevant"`
		Priority      string   `json:"priority"`
		Action        string   `json:"action"`
		ImpactSummary string   `json:"impact_summary"`
		AffectedNames []string `json:"affected_names"`
		RiskNote      string   `json:"risk_note"`
	}
	llmCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	_, _, _, err := s.Inference.CompleteJSONDetailed(llmCtx, sys, user, jin10ImpactTokenBudget, false, &resp)
	cancel()
	if err == nil && resp.Relevant && strings.TrimSpace(resp.ImpactSummary) == "" {
		err = errors.New("金十事件影响评估返回空摘要")
	}
	if finish != nil {
		finish(infra.ClassifyDependencyFailure(err))
	}
	if err != nil {
		return fallback, nil
	}

	priority := strings.ToUpper(strings.TrimSpace(resp.Priority))
	if priority != "P0" && priority != "P1" && priority != "P2" {
		priority = fallback.Priority
	}
	if !resp.Relevant {
		priority = "P2"
	}
	action := "BRIEF"
	if strings.ToUpper(strings.TrimSpace(resp.Action)) == "HOLD_ALERT" || priority == "P0" {
		action = "HOLD_ALERT"
	}
	return &Jin10Impact{
		Relevant:      resp.Relevant,
		Priority:      priority,
		Action:        action,
		ImpactSummary: strings.TrimSpace(resp.ImpactSummary),
		AffectedNames: resp.AffectedNames,
		RiskNote:      strings.TrimSpace(resp.RiskNote),
		Fallback:      false,
	}, nil
}

func buildFallbackJin10Impact(in Jin10EventInput) *Jin10Impact {
	priority := "P1"
	action := "BRIEF"
	if in.DirectHolding {
		priority = "P0"
		action = "HOLD_ALERT"
	}
	summary := in.Headline
	if strings.TrimSpace(in.Detail) != "" && in.Detail != in.Headline {
		summary = in.Headline + "；" + in.Detail
	}
	return &Jin10Impact{
		Relevant:      true,
		Priority:      priority,
		Action:        action,
		ImpactSummary: summary,
		RiskNote:      "请结合次日竞价或盘中量价承接验证，勿情绪化追涨杀跌。",
		Fallback:      true,
	}
}
