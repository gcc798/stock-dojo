// Package jin10 封装金十数据 MCP 会话与财经数据契约。
package jin10

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"stock-dojo/internal/infra"
)

const (
	// endpoint 金十MCP的服务地址
	endpoint = "https://mcp.jin10.com/mcp"
	// catalogURI 金十报价品种目录资源标识
	catalogURI = "quote://codes"
	// requestTimeout 单个金十请求的超时上限
	requestTimeout = 10 * time.Second
)

var codePattern = regexp.MustCompile(`\b[A-Z][A-Z0-9._-]{2,19}\b`)

// Client 管理 MCP 会话、工具发现和按工具划分的日预算。
type Client struct {
	transport *mcp.StreamableClientTransport // 负责流式HTTP和会话协议的MCP传输
	breaker   infra.Breaker                  // 按金十服务隔离请求故障
	mu        sync.Mutex                     // 保护会话、发现目录和日额度
	session   *mcp.ClientSession             // 当前已握手并发现能力的会话
	tools     map[string]bool                // 当前会话公开的工具名称
	codes     map[string]bool                // 报价品种目录中的有效代码
	budgetDay string                         // 额度所属的北京时间自然日
	counts    map[string]int                 // 当天按工具累计的请求次数
}

// NewClient 创建金十客户端，凭据仅用于发送授权头。
func NewClient(token string) *Client {
	return newClient(endpoint, token)
}

func newClient(url, token string) *Client {
	httpClient := &http.Client{Timeout: requestTimeout, Transport: bearerTransport{token: token}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{
		transport: &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1},
		breaker:   infra.Breaker{Config: infra.BreakerConfig{Failures: 3, CooldownSeconds: 60}},
	}
}

type bearerTransport struct {
	token string // 只用于请求认证头的金十令牌
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	res, err := http.DefaultTransport.RoundTrip(req)
	if err == nil && (res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusUnauthorized ||
		res.StatusCode == http.StatusForbidden || res.StatusCode >= 500) {
		res.Body.Close()
		return nil, infra.StatusError(res)
	}
	return res, err
}

// Close 关闭当前 MCP 会话。
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session == nil {
		return nil
	}
	err := c.session.Close()
	c.session = nil
	return err
}

// connect 由 SDK 执行握手与通知，同一会话只发现一次工具和资源。
func (c *Client) connect(ctx context.Context, tool, code string) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if c.session == nil {
		client := mcp.NewClient(&mcp.Implementation{Name: "stock-dojo", Version: "1"}, nil)
		session, err := client.Connect(ctx, c.transport, nil)
		if err != nil {
			return nil, fmt.Errorf("建立金十 MCP 会话: %w", err)
		}
		if err := c.discover(ctx, session); err != nil {
			session.Close()
			return nil, err
		}
		c.session = session
	}
	if !c.tools[tool] {
		return nil, fmt.Errorf("金十未开放工具 %s", tool)
	}
	if code != "" && !c.codes[code] {
		return nil, fmt.Errorf("品种 %s 未出现在金十报价目录", code)
	}
	return c.session, nil
}

func (c *Client) discover(ctx context.Context, session *mcp.ClientSession) error {
	tools := make(map[string]bool)
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		tools[tool.Name] = true
	}
	var catalog bool
	for resource, err := range session.Resources(ctx, nil) {
		if err != nil {
			return err
		}
		catalog = catalog || resource.URI == catalogURI
	}
	codes := make(map[string]bool)
	if catalog {
		res, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: catalogURI})
		if err != nil {
			return err
		}
		for _, item := range res.Contents {
			for _, code := range codePattern.FindAllString(item.Text+" "+string(item.Blob), -1) {
				codes[code] = true
			}
		}
	}
	c.tools, c.codes = tools, codes
	return nil
}
