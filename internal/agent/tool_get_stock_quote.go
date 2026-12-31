package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"stock-dojo/internal/market"
	"strings"
)

// stockQuoteTool 即时查价只请求指定股票的报价，不调用整套个股分析。
type stockQuoteTool struct {
	client *market.Client // 负责定向查价和复用本地报价的行情客户端
}

func (*stockQuoteTool) Name() string { return "get_stock_quote" }

func (*stockQuoteTool) Description() string {
	return "按六位股票代码查询 A 股最新报价及行情时点。用户问现在多少钱或只核对现价时用此工具。"
}

func (*stockQuoteTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "required": []string{"code"}, "properties": map[string]any{"code": map[string]string{"type": "string", "description": "六位 A 股股票代码"}}}
}

func (t *stockQuoteTool) Execute(ctx context.Context, raw json.RawMessage, _ *RunState) (ToolResult, error) {
	var args struct {
		Code string `json:"code"` // 对应的业务状态码或标的标识
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, err
	}
	code := market.ExtractCode(args.Code)
	if code == "" || code != args.Code {
		return ToolResult{}, errors.New("需要准确的六位股票代码")
	}
	quotes, err := t.client.QueryQuotes(ctx, []string{code}, false)
	if err != nil || quotes[code].Price <= 0 {
		quotes, err = t.client.LatestQuotes(ctx, []string{code})
		if err != nil || quotes[code].Price <= 0 {
			return ToolResult{Content: "暂无可确认的报价"}, nil
		}
		return formatQuote(code, quotes[code], "最近保存的报价")
	}
	switch quotes[code].LiveQuote().TimeStatus {
	case "previous_session":
		return formatQuote(code, quotes[code], "较早交易时段的报价")
	case "unverified":
		return formatQuote(code, quotes[code], "源时点未确认的报价")
	case "delayed":
		return formatQuote(code, quotes[code], "时点滞后的盘中报价")
	}
	return formatQuote(code, quotes[code], "报价查询结果")
}

func formatQuote(code string, quote market.PoolStock, label string) (ToolResult, error) {
	raw, err := json.Marshal(quote.LiveQuote())
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Content: fmt.Sprintf("%s %s：%s", code, label, string(raw))}, nil
}

func asksOnlyQuote(text string) bool {
	for _, cue := range []string{"为什么", "分时", "走势", "复盘", "分析"} {
		if strings.Contains(text, cue) {
			return false
		}
	}
	for _, cue := range []string{"多少钱", "什么价格", "现在多少", "股价", "最新价", "现价", "报价"} {
		if strings.Contains(text, cue) {
			return true
		}
	}
	return false
}
