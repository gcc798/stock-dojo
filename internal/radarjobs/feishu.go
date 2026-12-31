package radarjobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

const (
	feishuBaseURL        = "https://open.feishu.cn"
	feishuPollInterval   = 3 * time.Second
	feishuRequestTimeout = 6 * time.Second
	maxFeishuResponse    = 1 << 20
)

// FeishuConfig 控制是否推送、消息链接和通知最长可重试时间。
type FeishuConfig struct {
	Enabled            bool   `json:"enabled"`
	DashboardURL       string `json:"dashboard_url"`
	RetryWindowSeconds int    `json:"retry_window_seconds"`
}

// FeishuNotifier 将大师正式入选结果写入待发队列，并在独立循环内发送。
type FeishuNotifier struct {
	now                         func() time.Time
	cfg                         Config
	db                          *store.Store
	appID, appSecret, recipient string
	breaker                     utils.Breaker
	httpClient                  *http.Client
	baseURL                     string
	accessToken                 string // 仅发送循环访问
	tokenExpires                time.Time
	mu                          sync.Mutex
	lastError                   string
}

// NewFeishu 加载私聊发送所需的服务端凭据，启用后缺失凭据会报配置错误。
func NewFeishu(cfg Config, db *store.Store, appID, secret, recipient string) (*FeishuNotifier, error) {
	if !cfg.Feishu.Enabled {
		return nil, nil
	}
	if appID == "" || secret == "" || !strings.HasPrefix(recipient, "ou_") || len(recipient) <= 3 {
		return nil, errors.New("飞书推送需要 FEISHU_APP_ID、FEISHU_APP_SECRET 和 FEISHU_RADAR_OPEN_ID")
	}
	return &FeishuNotifier{
		now: market.ShanghaiNow, cfg: cfg, db: db, appID: appID, appSecret: secret, recipient: recipient, baseURL: feishuBaseURL,
		breaker:    utils.Breaker{Config: cfg.FeishuBreaker},
		httpClient: &http.Client{Timeout: feishuRequestTimeout, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

// SaveReview 持久化完整报告，并原子登记本轮数据齐全的正式入选机会。
func (n *FeishuNotifier) SaveReview(ctx context.Context, rec knowledge.RadarReportRecord, report *radar.Report) error {
	now := n.now()
	var rows []store.RadarNotification
	if report.MasterID == n.cfg.MasterID && notificationEligible(report, now, n.cfg.SnapshotMaxAgeSeconds) {
		captured, _ := time.ParseInLocation("2006-01-02 15:04:05", report.CapturedAt, now.Location())
		expires := minTime(captured.Add(time.Duration(n.cfg.SnapshotMaxAgeSeconds)*time.Second),
			now.Add(time.Duration(n.cfg.Feishu.RetryWindowSeconds)*time.Second))
		for _, card := range report.Candidates {
			if !eligibleCard(report, card) {
				continue
			}
			key := strings.Join([]string{report.TradeDate, report.MasterID, card.Code, n.recipient}, "/")
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:32]
			message := fmt.Sprintf("%s · 今日精选机会\n%s %s\n行情时点 %s\n观察理由 %s", report.MasterName, card.Code, card.Name, report.CapturedAt, card.Verdict.Thesis)
			if card.Verdict.RiskNote != "" {
				message += "\n风险 " + card.Verdict.RiskNote
			}
			message += "\n看板 " + n.cfg.Feishu.DashboardURL
			rows = append(rows, store.RadarNotification{ID: id, TradeDate: report.TradeDate, MasterID: report.MasterID,
				Code: card.Code, Recipient: n.recipient, Message: message, ExpiresNS: expires.UnixNano()})
		}
	}
	return n.db.SaveRadarReview(ctx, rec, rows)
}

func minTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

func notificationEligible(report *radar.Report, now time.Time, maxAgeSeconds int) bool {
	if report.Mode != "ai" || report.TradeDate != now.Format(time.DateOnly) || report.SessionState != "盘中实时" ||
		!inSession(now.Format("15:04")) || report.MarketView == nil || report.MarketView.Fallback ||
		report.MarketView.NoBuyMode || report.MarketView.EvaluatedAt == "" || report.Breadth == nil ||
		report.Breadth.TradeDate != report.TradeDate || len(report.Indices) == 0 || len(report.FocusCodes) == 0 {
		return false
	}
	captured, err := time.ParseInLocation("2006-01-02 15:04:05", report.CapturedAt, now.Location())
	return err == nil && !now.Before(captured) && now.Sub(captured) < time.Duration(maxAgeSeconds)*time.Second
}

func eligibleCard(report *radar.Report, card radar.CandidateCard) bool {
	return slices.Contains(report.FocusCodes, card.Code) && card.Price > 0 &&
		card.Verdict != nil && card.Verdict.Verdict == "focus" && strings.TrimSpace(card.Verdict.Thesis) != "" &&
		card.Intraday != nil && card.Intraday.TradeDate == report.TradeDate && card.Intraday.PointsCount > 0
}

// Start 启动单消费者并返回停止函数；服务器关闭时等待在途发送。
func (n *FeishuNotifier) Start(ctx context.Context) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(feishuPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := n.dispatch(ctx, n.now()); err != nil && ctx.Err() == nil {
					slog.Warn("读取或更新飞书待发队列失败", "error", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// Status 提供发送冷却截止时间、最近错误和当前待发数量。
func (n *FeishuNotifier) Status(ctx context.Context) map[string]any {
	n.mu.Lock()
	lastError := n.lastError
	n.mu.Unlock()
	status := map[string]any{"last_error": lastError}
	if until := n.breaker.OpenUntil(); !until.IsZero() {
		status["blocked_until"] = until
	}
	if count, err := n.db.CountPendingRadarNotifications(ctx, n.recipient); err == nil {
		status["pending"] = count
	}
	return status
}

// dispatch 再次检查最新报告中的有效机会，同一条记录沿用相同的请求去重标识。
func (n *FeishuNotifier) dispatch(ctx context.Context, now time.Time) error {
	rows, err := n.db.RadarNotificationsDue(ctx, n.recipient, now)
	if err != nil {
		return err
	}
	for _, row := range rows {
		rec, err := n.db.LatestRadarReport(ctx, row.MasterID)
		if err != nil {
			return err
		}
		var latest radar.Report
		if json.Unmarshal([]byte(rec.ReportJSON), &latest) != nil {
			return errors.New("无法解析飞书待发记录对应的看板")
		}
		// 快刷继承最近一次已完成的同日模型研判，发送前仍以最新快照复核。
		latest.Mode = "ai"
		current := n.now()
		state := "expired"
		next := current
		if row.TradeDate == latest.TradeDate && current.UnixNano() < row.ExpiresNS &&
			notificationEligible(&latest, current, n.cfg.SnapshotMaxAgeSeconds) &&
			slices.ContainsFunc(latest.Candidates, func(card radar.CandidateCard) bool { return card.Code == row.Code && eligibleCard(&latest, card) }) {
			err := n.send(ctx, row)
			if errors.Is(err, utils.ErrCircuitOpen) || ctx.Err() != nil {
				return nil
			}
			state = "sent"
			n.mu.Lock()
			n.lastError = ""
			if err != nil {
				n.lastError = err.Error()
				state = "failed"
				if retryable, delay := feishuFailure(err); retryable {
					next = current.Add(max(delay, 10*time.Second*time.Duration(1<<min(row.Attempts, 4))))
					state = "pending"
				}
			}
			n.mu.Unlock()
		}
		if err := n.db.UpdateRadarNotification(ctx, row.ID, state, next); err != nil {
			return err
		}
	}
	return nil
}

type feishuResponse struct {
	Code   *int   `json:"code"`
	Token  string `json:"tenant_access_token"`
	Expire int    `json:"expire"`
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

// send 按同一个飞书依赖的熔断状态发送消息，租户令牌按有效期缓存在内存。
func (n *FeishuNotifier) send(ctx context.Context, row store.RadarNotification) (resultErr error) {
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
	content, err := json.Marshal(map[string]string{"text": row.Message})
	if err != nil {
		return err
	}
	var response feishuResponse
	err = n.post(ctx, "/open-apis/im/v1/messages?receive_id_type=open_id", n.accessToken, map[string]string{
		"receive_id": row.Recipient, "msg_type": "text", "content": string(content), "uuid": row.ID,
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
	link, err := url.Parse(c.DashboardURL)
	if err != nil || link.Scheme != "https" || link.Host == "" || link.User != nil || link.RawQuery != "" {
		return errors.New("飞书推送需要不含凭据及查询参数的 HTTPS 看板地址")
	}
	if c.RetryWindowSeconds < 10 || c.RetryWindowSeconds > 900 {
		return errors.New("飞书推送重试时限应为 10 至 900 秒")
	}
	return nil
}
