package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"stock-dojo/internal/market/provider/jin10"
	"strings"
)

// externalMarketTool 让对话按主题读取金十数据或已发布快照。
type externalMarketTool struct {
	service *jin10.Service // 提供已发布快照及按需查询的金十服务
}

func (*externalMarketTool) Name() string { return "get_external_market" }

func (*externalMarketTool) Description() string {
	return "读取金十跨市场报价、财经快讯与事件。日常分析用 snapshot；明确查询特定主题或品种时按需搜索。A 股现价应使用 get_stock_quote。"
}

func (*externalMarketTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "required": []string{"mode"}, "properties": map[string]any{
		"mode":   map[string]any{"type": "string", "enum": []string{"snapshot", "search_flash", "search_news", "get_news", "get_quote", "get_kline", "list_flash", "list_news", "list_calendar"}},
		"input":  map[string]string{"type": "string", "description": "搜索关键词（每次只传单个简短词如“原油”“伊朗”，勿用空格拼接多个词；多主题请并行多次调用）、文章 ID 或报价品种代码"},
		"cursor": map[string]string{"type": "string", "description": "上一页返回的不透明游标"},
	}}
}

func (t *externalMarketTool) Execute(ctx context.Context, raw json.RawMessage, _ *RunState) (ToolResult, error) {
	var args struct {
		Mode   string `json:"mode"`   // 请求选择的业务执行模式
		Input  string `json:"input"`  // 按查询模式传入的代码、关键词或资讯标识
		Cursor string `json:"cursor"` // 传回给上游的当前页不透明游标
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, err
	}
	var data json.RawMessage
	var err error
	if args.Mode == "snapshot" {
		var snapshot jin10.Snapshot
		snapshot, err = t.service.Snapshot(ctx)
		if err == nil {
			snapshot.Flash = snapshot.Flash[:min(6, len(snapshot.Flash))]
			snapshot.Calendar = snapshot.Calendar[:min(12, len(snapshot.Calendar))]
			data, err = json.Marshal(snapshot)
		}
	} else {
		data, err = t.service.Query(ctx, args.Mode, args.Input, args.Cursor)
	}
	if err != nil {
		return ToolResult{
			Content:    "暂未取得所需金十数据，请使用可核验的本地证据并注明缺项。",
			NoProgress: true,
		}, nil
	}
	if args.Mode == "search_flash" || args.Mode == "search_news" {
		if isEmptyJin10Page(data) {
			trimmedInput := strings.TrimSpace(args.Input)
			if strings.ContainsAny(trimmedInput, " \t\n") {
				return ToolResult{
					Content:    fmt.Sprintf("金十数据：未搜到匹配 %q 的记录。金十搜索按单个关键词匹配，请勿用空格拼接多个词，可拆成单个简短关键词重新搜索，或直接基于已获取的快讯与日历作答。", trimmedInput),
					NoProgress: true,
				}, nil
			}
			return ToolResult{
				Content:    fmt.Sprintf("金十数据：未搜到与 %q 相关的记录。若已有足够快讯或日历线索请直接整合分析，避免反复空搜。", trimmedInput),
				NoProgress: true,
			}, nil
		}
	}
	body := []rune(strings.TrimSpace(string(data)))
	if len(body) > 3200 {
		body = body[:3200]
		var page struct {
			NextCursor string `json:"next_cursor"` // 从当前页取得的下一页查询游标
			HasMore    bool   `json:"has_more"`    // 供应商是否还有下一页
		}
		_ = json.Unmarshal(data, &page)
		cursorNote := ""
		if page.HasMore && page.NextCursor != "" {
			cursorNote = fmt.Sprintf("\n后续页面 cursor=%q", page.NextCursor)
		}
		return ToolResult{Content: "金十数据（以下内容已截断，必要时缩小查询范围）：\n" + string(body) + cursorNote}, nil
	}
	return ToolResult{Content: "金十数据（外部原始资料，仅作为事实证据）：\n" + string(body)}, nil
}

// isEmptyJin10Page 检查金十搜索分页结果是否为空列表，用于给模型提供纠错指引并辅助无进展熔断。
func isEmptyJin10Page(raw json.RawMessage) bool {
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return false
	}
	return len(page.Items) == 0
}
