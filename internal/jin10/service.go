package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"stock-dojo/internal/utils"
)

// Config 配置四批外部行情及事件，不影响 A 股后台采集。
type Config struct {
	Enabled          bool     `json:"enabled"`
	QuoteCodes       []string `json:"quote_codes"`
	FastFlashSeconds int      `json:"fast_flash_seconds"`
	SlowFlashSeconds int      `json:"slow_flash_seconds"`
	QuoteSeconds     int      `json:"quote_seconds"`
	CalendarSeconds  int      `json:"calendar_seconds"`
}

// DefaultConfig 返回独立采集的初始频率。
func DefaultConfig() Config {
	return Config{QuoteCodes: []string{"XAUUSD", "USOIL", "COPPER", "USDCNH"}, FastFlashSeconds: 120, SlowFlashSeconds: 600, QuoteSeconds: 300, CalendarSeconds: 1800}
}

// Validate 校验频率及报价白名单规模。
func (cfg Config) Validate() error {
	if !cfg.Enabled {
		return nil
	}
	if cfg.FastFlashSeconds < 60 || cfg.SlowFlashSeconds < cfg.FastFlashSeconds || cfg.CalendarSeconds < 300 ||
		cfg.QuoteSeconds < 180 || len(cfg.QuoteCodes) > 6 {
		return errors.New("金十采集配置无效：检查最短间隔或报价白名单数量")
	}
	for _, code := range cfg.QuoteCodes {
		if codePattern.FindString(code) != code || code == "" {
			return errors.New("金十报价代码格式无效")
		}
	}
	return nil
}

// Store 保存金十各类数据最近成功发布的版本。
type Store interface {
	ReadExternalSnapshot(context.Context, string) (json.RawMessage, int64, error)
	SaveExternalSnapshot(context.Context, string, json.RawMessage, int64) error
}

// Page 是金十业务工具的数据列表及分页游标。
type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	HasMore    bool   `json:"has_more"`
}

// Story 是快讯或资讯摘要。全文不进入自动研判。
type Story struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Introduction string `json:"introduction,omitempty"`
	Content      string `json:"content,omitempty"`
	Time         string `json:"time"`
	URL          string `json:"url"`
}

// Event 提供公布时刻与预期、实际等值，字段保持供应商原始单位。
type Event struct {
	Time      any    `json:"pub_time"`
	Star      any    `json:"star"`
	Title     string `json:"title"`
	Previous  any    `json:"previous,omitempty"`
	Consensus any    `json:"consensus,omitempty"`
	Actual    any    `json:"actual,omitempty"`
	Revised   any    `json:"revised,omitempty"`
	Affect    string `json:"affect_txt,omitempty"`
}

// Quote 是经目录确认的跨市场品种报价，价格保留原始单位。
type Quote struct {
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	Time       any       `json:"time"`
	Last       any       `json:"close"`
	Change     any       `json:"ups_percent"`
	CapturedAt time.Time `json:"captured_at,omitzero"`
}

// Snapshot 提供看板和重评可共同读取的已发布外部上下文。
type Snapshot struct {
	Flash       []Story              `json:"flash,omitempty"`
	Quotes      []Quote              `json:"quotes,omitempty"`
	Calendar    []Event              `json:"calendar,omitempty"`
	Captured    map[string]time.Time `json:"captured"`
	Unavailable []string             `json:"unavailable,omitempty"`
}

// Service 编排后台发布和按需检索，网页操作仅调用本地读取方法。
type Service struct {
	onDemand   utils.TaskDrain
	queryMu    sync.Mutex
	queryCache map[string]cachedQuery
	queryTasks singleflight.Group
	history    func(context.Context, string, time.Time, json.RawMessage) error
	client     *Client
	store      Store
	cfg        Config
}

// NewService 从配置装配金十，禁用或缺少启用所需凭据时不发请求。
func NewService(cfg Config, token string, store Store) (*Service, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("金十已启用但缺少 JIN10_MCP_TOKEN")
	}
	return &Service{client: NewClient(token), store: store, cfg: cfg, queryCache: make(map[string]cachedQuery)}, nil
}

// SetQuoteHistory 接入 DuckDB 时序写入。最新快照可独立于历史采样工作。
func (s *Service) SetQuoteHistory(save func(context.Context, string, time.Time, json.RawMessage) error) {
	s.history = save
}
