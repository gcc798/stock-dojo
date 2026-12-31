package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"stock-dojo/internal/utils"
)

var errToolResponse = errors.New("金十工具返回业务错误")

// call 仅使用 structuredContent 作为业务结果，过期会话最多重连一次。
func (c *Client) call(ctx context.Context, tool string, args map[string]any, background bool) (data json.RawMessage, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	finish, err := c.breaker.Begin(time.Now())
	if err != nil {
		return nil, err
	}
	defer func() {
		if errors.Is(resultErr, errDailyLimit) || errors.Is(resultErr, errToolResponse) {
			finish(false, 0)
			return
		}
		var status *utils.HTTPStatusError
		var network net.Error
		if errors.As(resultErr, &status) || errors.As(resultErr, &network) || errors.Is(resultErr, context.DeadlineExceeded) {
			finish(utils.ClassifyDependencyFailure(resultErr))
			return
		}
		finish(false, 0)
	}()
	code, _ := args["code"].(string)
	for range 2 {
		session, err := c.connect(ctx, tool, code)
		if err != nil {
			return nil, err
		}
		if err := c.reserve(tool, background, false); err != nil {
			return nil, err
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, mcp.ErrSessionMissing) {
			c.mu.Lock()
			if c.session == session {
				c.session = nil
				session.Close()
			}
			c.mu.Unlock()
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("金十 MCP 工具 %s: %w", tool, err)
		}
		return c.decode(tool, result)
	}
	return nil, errors.New("金十 MCP 会话重连后仍不可用")
}

func (c *Client) decode(tool string, result *mcp.CallToolResult) (json.RawMessage, error) {
	// dailyMessage 识别上游工具日额度用尽时使用的提示前缀
	const dailyMessage = "今日该工具调用次数已达上限"
	if result.IsError {
		for _, item := range result.Content {
			if txt, ok := item.(*mcp.TextContent); ok && strings.Contains(txt.Text, dailyMessage) {
				c.reserve(tool, false, true)
				return nil, errDailyLimit
			}
		}
		return nil, errToolResponse
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return nil, err
	}
	var response struct {
		Status  int             `json:"status"`  // 业务记录状态或供应商业务状态码
		Message string          `json:"message"` // 服务或模型返回的消息体
		Data    json.RawMessage `json:"data"`    // 接口的结构化业务数据
	}
	if err = json.Unmarshal(raw, &response); err != nil {
		return nil, err
	}
	if strings.Contains(response.Message, dailyMessage) {
		c.reserve(tool, false, true)
		return nil, errDailyLimit
	}
	if response.Status != 0 && response.Status != http.StatusOK {
		return nil, fmt.Errorf("%w（状态 %d）", errToolResponse, response.Status)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" {
		return nil, errors.New("金十未返回有效的结构化 data")
	}
	return response.Data, nil
}
