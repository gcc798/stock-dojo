package radarjobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-yaml"

	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/infra"
)

// Window 是上海时间的连续采集区间，起止均为 HH:MM，结束时刻不包含在内。
type Window struct {
	Start string `json:"start" yaml:"start"` // 北京时间的起始时分，包含边界
	End   string `json:"end" yaml:"end"`     // 北京时间的结束时分，不含边界
}

// ProactiveConfig 控制主动感知哨兵、时段锚点简报和盘中持仓盯盘的默认参数。
type ProactiveConfig struct {
	AuctionBriefAt        string  `json:"auction_brief_at" yaml:"auction_brief_at"`               // 集合竞价定型预案触发时分，默认 09:26
	CloseReviewAt         string  `json:"close_review_at" yaml:"close_review_at"`                 // 盘后复盘总结触发时分，默认 15:20
	HoldingPollSeconds    int     `json:"holding_poll_seconds" yaml:"holding_poll_seconds"`       // 盘中持仓与重点自选轻量盯盘间隔，单位秒，默认 20
	StopLossPct           float64 `json:"stop_loss_pct" yaml:"stop_loss_pct"`                     // 持仓默认止损风控触发阈值（负数百分比，如 -5 表示 -5%）
	TakeProfitPct         float64 `json:"take_profit_pct" yaml:"take_profit_pct"`                 // 持仓默认止盈兑现提醒阈值（正数百分比，如 8 表示 +8%）
	PullbackPct           float64 `json:"pullback_pct" yaml:"pullback_pct"`                       // 持仓较日内高点回撤触发风控阈值（百分比，如 3.5 表示回撤 3.5%）
	ActionCooldownSeconds int     `json:"action_cooldown_seconds" yaml:"action_cooldown_seconds"` // 同一标的同方向操作指令冷却秒数，默认 900
	Jin10QuietStart       string  `json:"jin10_quiet_start" yaml:"jin10_quiet_start"`             // 金十 P1 推送夜间免打扰起始时分，默认 23:00
	Jin10QuietEnd         string  `json:"jin10_quiet_end" yaml:"jin10_quiet_end"`                 // 金十 P1 推送夜间免打扰结束时分，默认 07:30
	Jin10QuoteSwingPct    float64 `json:"jin10_quote_swing_pct" yaml:"jin10_quote_swing_pct"`     // 外围品种短时涨跌幅异动阈值（百分比，默认 2.0）
}

// Config 保存后台任务和网页读取的时序设置。
type Config struct {
	PoolSyncAt            string              `json:"pool_sync_at" yaml:"pool_sync_at"`                         // 盘后三日票池同步时点
	PublicSourceWorkers   int                 `json:"public_source_workers" yaml:"public_source_workers"`       // 每个公开行情备源的最大并发数
	PublicSourceGapMS     int                 `json:"public_source_gap_ms" yaml:"public_source_gap_ms"`         // 公开备源启动新请求的最小毫秒间隔
	Jin10                 jin10.Config        `json:"jin10" yaml:"jin10"`                                       // 金十快讯、报价和财经日历的独立采集配置
	ReviewOnNewCandidates bool                `json:"review_on_new_candidates" yaml:"review_on_new_candidates"` // 候选变化是否允许触发临时大师重评
	ReviewCooldownSeconds int                 `json:"review_cooldown_seconds" yaml:"review_cooldown_seconds"`   // 事件触发重评的最小冷却秒数
	Feishu                FeishuConfig        `json:"feishu" yaml:"feishu"`                                     // 飞书推送设置
	Proactive             ProactiveConfig     `json:"proactive" yaml:"proactive"`                               // 主动感知与操作指示哨兵设置
	MarketBreaker         infra.BreakerConfig `json:"market_breaker" yaml:"market_breaker"`                     // 行情源熔断阈值和持续时间
	ModelBreaker          infra.BreakerConfig `json:"model_breaker" yaml:"model_breaker"`                       // 模型重评熔断阈值和持续时间
	FeishuBreaker         infra.BreakerConfig `json:"feishu_breaker" yaml:"feishu_breaker"`                     // 飞书推送熔断阈值和持续时间

	Enabled                bool     `json:"enabled" yaml:"enabled"`                                   // 是否运行后台交易日任务
	CatchupOnStart         bool     `json:"catchup_on_start" yaml:"catchup_on_start"`                 // 服务启动或休眠唤醒时是否自动执行有界数据补录
	MasterID               string   `json:"master_id" yaml:"master_id"`                               // 接受定时采集和大师重评的主大师
	CollectIntervalSeconds int      `json:"collect_interval_seconds" yaml:"collect_interval_seconds"` // 采集窗口内的固定间隔，单位秒
	CollectWindows         []Window `json:"collect_windows" yaml:"collect_windows"`                   // 允许周期性采集的上海时段
	CollectAt              []string `json:"collect_at" yaml:"collect_at"`                             // 独立于窗口间隔的固定采集时分
	ReviewAt               []string `json:"review_at" yaml:"review_at"`                               // 固定重评触发时分
	ReviewIntervalMinutes  int      `json:"review_interval_minutes" yaml:"review_interval_minutes"`   // 窗口内的周期性重评间隔，零表示不启用
	SnapshotMaxAgeSeconds  int      `json:"snapshot_max_age_seconds" yaml:"snapshot_max_age_seconds"` // 复用客观快照与推送校验的最大年龄，单位秒
	PollIntervalSeconds    int      `json:"poll_interval_seconds" yaml:"poll_interval_seconds"`       // 浏览器读取已发布快照的间隔，单位秒
}

// LoadConfig 加载 JSON 并验证时序。未指定路径时仅启用手动任务。
func LoadConfig(path string) (Config, error) {
	cfg := Config{
		PublicSourceWorkers: 1, PublicSourceGapMS: 1000,
		Jin10:                 jin10.DefaultConfig(),
		ReviewOnNewCandidates: true,
		ReviewCooldownSeconds: 300,
		Feishu:                FeishuConfig{Enabled: true, RetryWindowSeconds: 300},
		Proactive: ProactiveConfig{
			AuctionBriefAt:        "09:26",
			CloseReviewAt:         "15:20",
			HoldingPollSeconds:    20,
			StopLossPct:           -5.0,
			TakeProfitPct:         8.0,
			PullbackPct:           3.5,
			ActionCooldownSeconds: 900,
			Jin10QuietStart:       "23:00",
			Jin10QuietEnd:         "07:30",
			Jin10QuoteSwingPct:    2.0,
		},
		MarketBreaker: infra.BreakerConfig{Failures: 3, CooldownSeconds: 60},
		ModelBreaker:  infra.BreakerConfig{Failures: 2, CooldownSeconds: 300},
		FeishuBreaker: infra.BreakerConfig{Failures: 3, CooldownSeconds: 60},

		CatchupOnStart:         true,
		CollectIntervalSeconds: 180,
		CollectWindows:         []Window{{Start: "09:30", End: "11:30"}, {Start: "13:00", End: "15:00"}},
		CollectAt:              []string{"09:26", "15:05"},
		ReviewAt:               []string{"09:35", "10:15", "14:30"},
		SnapshotMaxAgeSeconds:  360,
		PollIntervalSeconds:    10,
	}
	if path != "" {
		file, err := os.Open(path)
		if err != nil {
			return Config{}, fmt.Errorf("打开看板任务配置: %w", err)
		}
		defer file.Close()
		ext := strings.ToLower(filepath.Ext(path))
		if ext == ".yaml" || ext == ".yml" {
			decoder := yaml.NewDecoder(file, yaml.DisallowUnknownField())
			if err := decoder.Decode(&cfg); err != nil {
				if errors.Is(err, io.EOF) {
					return Config{}, errors.New("看板任务配置不能为空")
				}
				return Config{}, fmt.Errorf("读取看板任务配置: %w", err)
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
				return Config{}, errors.New("看板任务配置应仅包含一个 YAML 文档")
			}
		} else {
			decoder := json.NewDecoder(file)
			decoder.DisallowUnknownFields()
			value := &cfg
			if err := decoder.Decode(&value); err != nil {
				return Config{}, fmt.Errorf("读取看板任务配置: %w", err)
			}
			if value == nil {
				return Config{}, errors.New("看板任务配置不能为空")
			}
			if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
				return Config{}, errors.New("看板任务配置应包含一个 JSON 对象")
			}
		}
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) validate() error {
	if c.PublicSourceWorkers < 1 || c.PublicSourceWorkers > 8 || c.PublicSourceGapMS < 100 || c.PublicSourceGapMS > 10000 {
		return errors.New("公开行情源并发或请求间隔配置无效")
	}
	if c.PoolSyncAt != "" && (!clockValid(c.PoolSyncAt) || c.PoolSyncAt < "15:05") {
		return errors.New("三日票池自动同步须在 15:05 之后")
	}
	if err := c.Jin10.Validate(); err != nil {
		return err
	}
	if err := c.Feishu.validate(); err != nil {
		return err
	}
	if err := c.Proactive.validate(); err != nil {
		return err
	}
	for _, breaker := range []infra.BreakerConfig{c.MarketBreaker, c.ModelBreaker, c.FeishuBreaker} {
		if breaker.Failures <= 0 || breaker.CooldownSeconds <= 0 || breaker.CooldownSeconds > 86400 {
			return errors.New("看板依赖熔断阈值及冷却时间无效")
		}
	}

	if c.CollectIntervalSeconds < 30 || c.CollectIntervalSeconds > 7200 ||
		c.ReviewCooldownSeconds < 30 || c.ReviewCooldownSeconds > 7200 ||
		c.PollIntervalSeconds < 1 || c.PollIntervalSeconds > 3600 ||
		c.SnapshotMaxAgeSeconds < c.CollectIntervalSeconds || c.SnapshotMaxAgeSeconds > 7200 ||
		c.ReviewIntervalMinutes < 0 || c.ReviewIntervalMinutes > 120 {
		return errors.New("看板任务间隔或快照有效期超出允许范围")
	}
	if c.ReviewIntervalMinutes > 0 && len(c.ReviewAt) != 0 {
		return errors.New("大师重评固定时点与固定间隔不能同时配置")
	}
	lastEnd := ""
	for _, window := range c.CollectWindows {
		if !clockValid(window.Start) || !clockValid(window.End) || window.Start >= window.End || window.Start < lastEnd {
			return fmt.Errorf("采集区间无效、无序或重叠: %s–%s", window.Start, window.End)
		}
		lastEnd = window.End
	}
	for _, at := range c.CollectAt {
		if !clockValid(at) {
			return fmt.Errorf("独立采集时点无效: %s", at)
		}
	}
	for _, at := range c.ReviewAt {
		if !clockValid(at) || !inSession(at) {
			return fmt.Errorf("大师重评时点不在连续交易时段: %s", at)
		}
	}
	return nil
}

func clockValid(value string) bool {
	clock, err := time.Parse("15:04", value)
	return err == nil && clock.Format("15:04") == value
}

func inSession(clock string) bool {
	return (clock >= "09:30" && clock < "11:30") || (clock >= "13:00" && clock < "15:00")
}

func (p ProactiveConfig) validate() error {
	if p.AuctionBriefAt != "" && !clockValid(p.AuctionBriefAt) {
		return fmt.Errorf("集合竞价预案时点无效: %s", p.AuctionBriefAt)
	}
	if p.CloseReviewAt != "" && (!clockValid(p.CloseReviewAt) || p.CloseReviewAt < "15:05") {
		return fmt.Errorf("盘后复盘时点须在 15:05 之后: %s", p.CloseReviewAt)
	}
	if p.HoldingPollSeconds < 10 || p.HoldingPollSeconds > 300 {
		return errors.New("盘中持仓盯盘间隔应为 10 至 300 秒")
	}
	if p.StopLossPct >= 0 || p.StopLossPct < -30 || p.TakeProfitPct <= 0 || p.TakeProfitPct > 100 {
		return errors.New("盘中持仓止损或止盈阈值超出合理范围")
	}
	if p.PullbackPct <= 0 || p.PullbackPct > 20 {
		return errors.New("盘中持仓回撤阈值应为 0 至 20 之间")
	}
	if p.ActionCooldownSeconds < 60 || p.ActionCooldownSeconds > 7200 {
		return errors.New("操作指令冷却秒数应为 60 至 7200 秒")
	}
	if p.Jin10QuietStart != "" && !clockValid(p.Jin10QuietStart) {
		return fmt.Errorf("金十静音起始时点无效: %s", p.Jin10QuietStart)
	}
	if p.Jin10QuietEnd != "" && !clockValid(p.Jin10QuietEnd) {
		return fmt.Errorf("金十静音结束时点无效: %s", p.Jin10QuietEnd)
	}
	if p.Jin10QuoteSwingPct <= 0 || p.Jin10QuoteSwingPct > 30 {
		return errors.New("金十外围报价异动阈值应为 0 至 30 之间")
	}
	return nil
}
