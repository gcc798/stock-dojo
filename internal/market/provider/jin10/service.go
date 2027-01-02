package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"stock-dojo/internal/infra"
)

// Config 配置四批外部行情及事件，不影响 A 股后台采集。
type Config struct {
	Enabled          bool     `json:"enabled" yaml:"enabled"`                       // 是否启用金十服务
	QuoteCodes       []string `json:"quote_codes" yaml:"quote_codes"`               // 定时采集的外部报价品种白名单
	FastFlashSeconds int      `json:"fast_flash_seconds" yaml:"fast_flash_seconds"` // 观察时段内快讯采集间隔，单位秒
	SlowFlashSeconds int      `json:"slow_flash_seconds" yaml:"slow_flash_seconds"` // 其他时段快讯采集间隔，单位秒
	QuoteSeconds     int      `json:"quote_seconds" yaml:"quote_seconds"`           // 报价采集间隔，单位秒
	CalendarSeconds  int      `json:"calendar_seconds" yaml:"calendar_seconds"`     // 财经日历采集间隔，单位秒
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
	Items      []T    `json:"items"`                 // 本页返回的业务条目
	NextCursor string `json:"next_cursor,omitempty"` // 请求下一页时原样传回的游标
	HasMore    bool   `json:"has_more"`              // 服务端是否还有下一页
}

// Story 是快讯或资讯摘要。全文不进入自动研判。
type Story struct {
	ID           string `json:"id"`                     // 用于分页去重和详情查询的资讯标识
	Title        string `json:"title"`                  // 资讯或快讯标题
	Introduction string `json:"introduction,omitempty"` // 供应商提供的导语
	Content      string `json:"content,omitempty"`      // 供应商正文或采集后保留的节选
	Time         string `json:"time"`                   // 上游发布时间字符串
	URL          string `json:"url"`                    // 可核对的资讯原文链接
}

// Event 提供公布时刻与预期、实际等值，字段保持供应商原始单位。
type Event struct {
	Time      any    `json:"pub_time"`             // 供应商返回的公布时间
	Star      any    `json:"star"`                 // 事件重要性星级
	Title     string `json:"title"`                // 经济指标或事件名称
	Previous  any    `json:"previous,omitempty"`   // 上一期公布值
	Consensus any    `json:"consensus,omitempty"`  // 市场一致预期
	Actual    any    `json:"actual,omitempty"`     // 本期实际公布值
	Revised   any    `json:"revised,omitempty"`    // 供应商给出的修正值
	Affect    string `json:"affect_txt,omitempty"` // 供应商提供的影响描述
}

// Quote 是经目录确认的跨市场品种报价，价格保留原始单位。
type Quote struct {
	Code       string    `json:"code"`                 // 报价目录中的品种代码
	Name       string    `json:"name"`                 // 品种名称
	Time       any       `json:"time"`                 // 上游报价时间
	Last       any       `json:"close"`                // 供应商报价响应中的最新价格
	Change     any       `json:"ups_percent"`          // 供应商给出的涨跌百分比
	CapturedAt time.Time `json:"captured_at,omitzero"` // 当前品种本次成功采集的时刻
}

// Snapshot 提供看板和重评可共同读取的已发布外部上下文。
type Snapshot struct {
	Flash       []Story              `json:"flash,omitempty"`       // 最近发布的快讯列表
	Quotes      []Quote              `json:"quotes,omitempty"`      // 最近发布的外部品种报价
	Calendar    []Event              `json:"calendar,omitempty"`    // 最近发布的财经日历
	Captured    map[string]time.Time `json:"captured"`              // 按数据类别保存的成功发布时间
	Unavailable []string             `json:"unavailable,omitempty"` // 本次读取或解码失败的数据类别
}

// Service 编排后台发布和按需检索，网页操作仅调用本地读取方法。
type Service struct {
	onDemand   infra.TaskDrain                                                 // 关停时停止接收并排空按需请求
	queryMu    sync.Mutex                                                      // 保护按需缓存的互斥锁
	queryCache map[string]cachedQuery                                          // 按工具及参数保存的按需结果
	queryTasks singleflight.Group                                              // 合并相同的在途查询
	history    func(context.Context, string, time.Time, json.RawMessage) error // 可选的外部报价时序记录回调
	onPublish  func(context.Context, string, any, time.Time)                   // 可选的增量发布通知回调，供主动哨兵消费
	client     *Client                                                         // 执行MCP调用和维护额度的客户端
	store      Store                                                           // 发布和读取各类快照的存储
	cfg        Config                                                          // 启动时校验后的采集配置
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
