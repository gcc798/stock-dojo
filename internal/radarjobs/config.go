package radarjobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"stock-dojo/internal/jin10"
	"stock-dojo/internal/utils"
)

// Window 是上海时间的连续采集区间，起止均为 HH:MM，结束时刻不包含在内。
type Window struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// Config 保存后台任务和网页读取的时序设置。
type Config struct {
	PoolSyncAt            string              `json:"pool_sync_at"`
	PublicSourceWorkers   int                 `json:"public_source_workers"`
	PublicSourceGapMS     int                 `json:"public_source_gap_ms"`
	Jin10                 jin10.Config        `json:"jin10"`
	ReviewOnNewCandidates bool                `json:"review_on_new_candidates"`
	ReviewCooldownSeconds int                 `json:"review_cooldown_seconds"`
	Feishu                FeishuConfig        `json:"feishu"`
	MarketBreaker         utils.BreakerConfig `json:"market_breaker"`
	ModelBreaker          utils.BreakerConfig `json:"model_breaker"`
	FeishuBreaker         utils.BreakerConfig `json:"feishu_breaker"`

	Enabled                bool     `json:"enabled"`
	MasterID               string   `json:"master_id"`
	CollectIntervalSeconds int      `json:"collect_interval_seconds"`
	CollectWindows         []Window `json:"collect_windows"`
	CollectAt              []string `json:"collect_at"`
	ReviewAt               []string `json:"review_at"`
	ReviewIntervalMinutes  int      `json:"review_interval_minutes"`
	SnapshotMaxAgeSeconds  int      `json:"snapshot_max_age_seconds"`
	PollIntervalSeconds    int      `json:"poll_interval_seconds"`
}

// LoadConfig 加载 JSON 并验证时序。未指定路径时仅启用手动任务。
func LoadConfig(path string) (Config, error) {
	cfg := Config{
		PublicSourceWorkers: 1, PublicSourceGapMS: 1000,
		Jin10:                 jin10.DefaultConfig(),
		ReviewOnNewCandidates: true,
		ReviewCooldownSeconds: 300,
		Feishu:                FeishuConfig{RetryWindowSeconds: 300},
		MarketBreaker:         utils.BreakerConfig{Failures: 3, CooldownSeconds: 60},
		ModelBreaker:          utils.BreakerConfig{Failures: 2, CooldownSeconds: 300},
		FeishuBreaker:         utils.BreakerConfig{Failures: 3, CooldownSeconds: 60},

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
	for _, breaker := range []utils.BreakerConfig{c.MarketBreaker, c.ModelBreaker, c.FeishuBreaker} {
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
