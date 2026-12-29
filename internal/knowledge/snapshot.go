package knowledge

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Snapshot 仅用于本次请求，时间按上海当地时间输入。事实由使用者判定。
type Snapshot struct {
	Symbol  string            // 股票代码或标的名称
	At      string            // 观察时点（上海时间 YYYY-MM-DDTHH:MM）
	Holding string            // 持仓状态（未持仓 / 已持仓）
	Period  string            // 操作周期（日内 / 短线 / 波段）
	Topic   string            // 拟对照的战法专题 ID
	Facts   map[string]string // 用户逐项判定的条件状态（满足 / 不满足 / 冲突 / 未知）
}

// Rule 描述用户需要核对的课堂事实及其来源。
type Rule struct {
	Label    string // 核对条件的中文名称
	ID       string // 对应知识原文片段 ID
	Optional bool   // 是否为辅助参考项（false 表示核心必要前提）
}

// Rules 限制快照可用范围，不将观察角度组合成交易信号。
func Rules(topic string) []Rule {
	switch topic {
	case "auction-31":
		return []Rule{{"指数与情绪配合", "e3a4feba:25", false}, {"题材方向明确", "e3a4feba:25", true}, {"在限定范围内综合比较竞价换手、金额和涨幅", "e3a4feba:4", false}}
	case "low-sideways":
		return []Rule{{"早盘高开", "faa4b435:5", false}, {"下探未跌破关键点位", "faa4b435:5", false}, {"早盘下探未放量", "faa4b435:6", false}, {"金额流入", "faa4b435:6", true}}
	case "trend-repair":
		return []Rule{{"属于主流题材", "762bc634:8", false}, {"主流题材尚未结束", "762bc634:8", false}, {"案例中的平台未明显跌破", "762bc634:8", false}}
	}
	return nil
}

// Compare 对照教学条件，明确区分缺失、冲突和辅助项，不作交易决定。
func Compare(ctx context.Context, db Repository, s Snapshot, now time.Time) (Answer, error) {
	rules := Rules(s.Topic)
	at, err := time.ParseInLocation("2006-01-02T15:04", s.At, time.FixedZone("上海", 8*3600))
	if err != nil || at.After(now) || strings.TrimSpace(s.Symbol) == "" || len([]rune(s.Symbol)) > 50 || len(rules) == 0 || (s.Holding != "未持仓" && s.Holding != "已持仓") || (s.Period != "日内" && s.Period != "短线" && s.Period != "波段") {
		return Answer{}, fmt.Errorf("请检查标的、过去或当前的上海时点、持仓、周期和课程")
	}
	result := Answer{Title: "已列前提均满足", Topic: s.Topic}
	seen := map[string]bool{}
	valid := map[string]bool{}
	var missing []string
	conflict, failed := false, false
	for _, rule := range rules {
		valid[rule.Label] = true
		value := s.Facts[rule.Label]
		if value == "" {
			value = "未知"
		}
		switch value {
		case "冲突":
			conflict = true
		case "未知":
			if !rule.Optional {
				missing = append(missing, rule.Label)
			}
		case "不满足":
			if !rule.Optional {
				failed = true
			}
		case "满足":
		default:
			return Answer{}, fmt.Errorf("无效事实状态")
		}
		if !seen[rule.ID] {
			row, err := db.Lookup(ctx, rule.ID)
			if err != nil {
				return Answer{}, err
			}
			result.Sources = append(result.Sources, row)
			seen[rule.ID] = true
		}
		label := rule.Label
		if rule.Optional {
			label += "（辅助）"
		}
		result.Points = append(result.Points, [4]string{value, label, rule.ID, ""})
	}
	for k := range s.Facts {
		if !valid[k] {
			return Answer{}, fmt.Errorf("条件与课程不匹配")
		}
	}
	switch {
	case conflict:
		result.Title = "证据冲突，请先核实"
	case failed:
		result.Title = "不符合所列前提"
	case len(missing) > 0:
		result.Title = "信息不足"
	}
	result.Message = fmt.Sprintf("%s · %s（上海时间）· %s · %s。事实由你提供，未经独立核验，仅适用于该时点。", s.Symbol, at.Format("2006-01-02 15:04"), s.Holding, s.Period)
	if len(missing) > 0 {
		result.Message += "请补充或核实：" + strings.Join(missing, "、") + "。"
	}
	if s.Holding == "已持仓" {
		result.Message += "需另核对原持仓理由和退出条件，缺少新买点不能推导出应当退出。"
	} else {
		result.Message += "本卡未覆盖完整入场触发条件，不能据此确认买点。"
	}
	return result, nil
}
