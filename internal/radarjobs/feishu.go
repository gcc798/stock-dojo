package radarjobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

const (
	// feishuBaseURL 飞书开放平台根地址
	feishuBaseURL = "https://open.feishu.cn"
	// feishuPollInterval 待发队列扫描间隔
	feishuPollInterval = 3 * time.Second
	// feishuRequestTimeout 单次飞书请求的网络超时
	feishuRequestTimeout = 6 * time.Second
	// maxFeishuResponse 允许读取的飞书响应体最大字节数
	maxFeishuResponse = 1 << 20
)

// FeishuConfig 控制是否推送、消息链接和通知最长可重试时间。
type FeishuConfig struct {
	Enabled            bool   `json:"enabled" yaml:"enabled"`                           // 是否启用精选机会与主动信号飞书私聊
	DashboardURL       string `json:"dashboard_url" yaml:"dashboard_url"`               // 通知中附带的可访问看板链接，留空则卡片省略跳转按钮
	RetryWindowSeconds int    `json:"retry_window_seconds" yaml:"retry_window_seconds"` // 单条通知可重试的最长时间，单位秒
}

// FeishuNotifier 将大师正式入选结果写入待发队列，并在独立循环内发送。
type FeishuNotifier struct {
	now                         func() time.Time // 可替换的当前时间函数
	cfg                         Config           // 推送资格及待发时效配置
	db                          *store.Store     // 保存与读取待发队列的SQLite存储
	appID, appSecret, recipient string           // 飞书应用身份和私聊接收者标识
	breaker                     utils.Breaker    // 约束飞书网络请求的熔断状态
	httpClient                  *http.Client     // 具有独立超时的飞书HTTP客户端
	baseURL                     string           // 飞书接口根地址，可在测试中替换
	accessToken                 string           // 仅发送循环访问
	tokenExpires                time.Time        // 应用访问令牌的过期时间
	mu                          sync.Mutex       // 保护推送状态和最近错误
	lastError                   string           // 供看板查阅的最近推送错误
}

// NewFeishu 加载私聊发送所需的服务端凭据；默认开启时若三项凭据均未设置则优雅降级，部分设置或格式无效时返回配置错误。
func NewFeishu(cfg Config, db *store.Store, appID, secret, recipient string) (*FeishuNotifier, error) {
	if !cfg.Feishu.Enabled {
		return nil, nil
	}
	appID = strings.TrimSpace(appID)
	secret = strings.TrimSpace(secret)
	recipient = strings.TrimSpace(recipient)
	if appID == "" && secret == "" && recipient == "" {
		slog.Info("飞书通知已默认开启，但尚未注入 FEISHU_APP_ID / FEISHU_APP_SECRET / FEISHU_RADAR_OPEN_ID，暂仅记录看板主动信号")
		return nil, nil
	}
	if appID == "" || secret == "" || !strings.HasPrefix(recipient, "ou_") || len(recipient) <= 3 {
		return nil, errors.New("飞书推送需要完整的 FEISHU_APP_ID、FEISHU_APP_SECRET 和 ou_ 开头的 FEISHU_RADAR_OPEN_ID")
	}
	return &FeishuNotifier{
		now: market.ShanghaiNow, cfg: cfg, db: db, appID: appID, appSecret: secret, recipient: recipient, baseURL: feishuBaseURL,
		breaker:    utils.Breaker{Config: cfg.FeishuBreaker},
		httpClient: &http.Client{Timeout: feishuRequestTimeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

type feishuResponse struct {
	Code   *int   `json:"code"`                // 返回的飞书业务状态码，空值表示协议异常
	Token  string `json:"tenant_access_token"` // 飞书返回的租户访问令牌
	Expire int    `json:"expire"`              // 令牌剩余有效秒数
}

type feishuCodeError int

func (e feishuCodeError) Error() string { return fmt.Sprintf("飞书业务错误 %d", int(e)) }

func feishuFailure(err error) (bool, time.Duration) {
	var code feishuCodeError
	if errors.As(err, &code) {
		switch code {
		case 99991400:
			return true, time.Second
		case 99991663:
			return true, 0
		default:
			return false, 0
		}
	}
	var status *utils.HTTPStatusError
	if errors.As(err, &status) && (status.Status == http.StatusUnauthorized || status.Status == http.StatusForbidden) {
		return false, 0
	}
	return utils.ClassifyDependencyFailure(err)
}

// send 按同一个飞书依赖的熔断状态发送消息，支持交互卡片与纯文本兜底，租户令牌按有效期缓存在内存。
func (n *FeishuNotifier) send(ctx context.Context, row store.ProactiveNotification) (resultErr error) {
	finish, err := n.breaker.Begin(time.Now())
	if err != nil {
		return err
	}
	defer func() {
		retry, delay := feishuFailure(resultErr)
		if resultErr != nil && !retry {
			delay = 15 * time.Minute
		}
		finish(resultErr != nil && !errors.Is(resultErr, context.Canceled), delay)
	}()
	if n.accessToken == "" || !time.Now().Before(n.tokenExpires) {
		var token feishuResponse
		err := n.post(ctx, "/open-apis/auth/v3/tenant_access_token/internal", "", map[string]string{"app_id": n.appID, "app_secret": n.appSecret}, &token)
		if err != nil {
			return err
		}
		if token.Token == "" || token.Expire <= 0 {
			return errors.New("飞书未返回有效凭证")
		}
		n.accessToken = token.Token
		n.tokenExpires = time.Now().Add(time.Duration(token.Expire-min(30, token.Expire/2)) * time.Second)
	}
	msgType := "text"
	contentStr := ""
	if row.MsgType == "interactive" && strings.TrimSpace(row.CardJSON) != "" {
		msgType = "interactive"
		contentStr = row.CardJSON
	} else {
		content, err := json.Marshal(map[string]string{"text": row.Message})
		if err != nil {
			return err
		}
		contentStr = string(content)
	}
	var response feishuResponse
	err = n.post(ctx, "/open-apis/im/v1/messages?receive_id_type=open_id", n.accessToken, map[string]string{
		"receive_id": row.Recipient, "msg_type": msgType, "content": contentStr, "uuid": row.ID,
	}, &response)
	var status *utils.HTTPStatusError
	if errors.Is(err, feishuCodeError(99991663)) || errors.As(err, &status) && status.Status == http.StatusUnauthorized {
		n.accessToken = ""
		return feishuCodeError(99991663)
	}
	return err
}

// post 发送飞书 JSON 请求；错误仅保留状态或错误码，避免泄露凭据和消息正文。
func (n *FeishuNotifier) post(ctx context.Context, path, token string, body any, out *feishuResponse) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := n.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return utils.StatusError(res)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxFeishuResponse)).Decode(out); err != nil {
		return fmt.Errorf("读取飞书响应: %w", err)
	}
	if out.Code == nil {
		return errors.New("飞书响应缺少状态码")
	}
	if *out.Code != 0 {
		return feishuCodeError(*out.Code)
	}
	return nil
}

func (c FeishuConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.DashboardURL) != "" {
		link, err := url.Parse(c.DashboardURL)
		if err != nil || link.Scheme != "https" || link.Host == "" || link.User != nil || link.RawQuery != "" {
			return errors.New("飞书推送看板地址需为不含凭据及查询参数的 HTTPS 链接")
		}
	}
	if c.RetryWindowSeconds < 10 || c.RetryWindowSeconds > 900 {
		return errors.New("飞书推送重试时限应为 10 至 900 秒")
	}
	return nil
}
