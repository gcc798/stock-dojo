// Package radar 实现配置驱动的多大师盘中/盘后实战看板，包含 0 Token 客观初筛、DuckDB 时序沉淀与两阶段 SSE 研判。
package radar

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// HardFilters 定义大师声明式硬过滤门槛（全部来自 masters/<id>/radar.json，不硬编码流派逻辑）。
type HardFilters struct {
	ExcludeST             bool    `json:"exclude_st"`                // 是否剔除 ST / *ST 风险股
	MinEstDailyAmountYi   float64 `json:"min_est_daily_amount_yi"`   // 盘中时间折算后的全天预估成交额下限（亿元）
	MinTurnoverPct        float64 `json:"min_turnover_pct"`          // 换手率下限（%）
	MaxTurnoverPct        float64 `json:"max_turnover_pct"`          // 换手率上限（%，0 表示不限）
	MinMarketCapYi        float64 `json:"min_market_cap_yi"`         // 流通市值下限（亿元，0 表示不限）
	MaxMarketCapYi        float64 `json:"max_market_cap_yi"`         // 流通市值上限（亿元，0 表示不限）
	MaxPE                 float64 `json:"max_pe"`                    // 动态市盈率上限（0 表示不限）
	MinPctChg             float64 `json:"min_pct_chg"`               // 当日涨跌幅下限（%）
	MaxPctChg             float64 `json:"max_pct_chg"`               // 当日涨跌幅上限（%）
	ExcludeOneWordLimitUp bool    `json:"exclude_one_word_limit_up"` // 是否排除全天一字无量涨停买不到的票
}

// TrackConfig 定义单个大师战法赛道的候选配额、理想区间与原子因子权重。
type TrackConfig struct {
	ID               string             `json:"id"`                 // 赛道唯一标识
	Name             string             `json:"name"`               // 赛道展示名称
	Description      string             `json:"description"`        // 赛道战法说明
	Quota            int                `json:"quota"`              // 本赛道最多选入的候选标的数
	IdealTurnoverMin float64            `json:"ideal_turnover_min"` // 理想换手率下限（%）
	IdealTurnoverMax float64            `json:"ideal_turnover_max"` // 理想换手率上限（%）
	IdealPctMin      float64            `json:"ideal_pct_min"`      // 理想涨跌幅区间下限（%）
	IdealPctMax      float64            `json:"ideal_pct_max"`      // 理想涨跌幅区间上限（%）
	Weights          map[string]float64 `json:"weights"`            // 原子因子键 -> 权重（自动归一化）
}

// Profile 描述单一位大师完整的实战看板选股策略，从 masters/<id>/radar.json 动态热加载。
type Profile struct {
	Version          string        `json:"version"`           // 配置版本号
	StyleSummary     string        `json:"style_summary"`     // 流派选股侧重一句话说明
	Sources          []string      `json:"sources"`           // 启用的市场级种子池列表
	HardFilters      HardFilters   `json:"hard_filters"`      // 硬过滤门槛
	Tracks           []TrackConfig `json:"tracks"`            // 动态战法赛道列表
	KnowledgeQueries []string      `json:"knowledge_queries"` // 大师研判时优先检索的知识库关键词列表
	AIGuidance       string        `json:"ai_guidance"`       // 大师看盘研判的专属口吻与风控纪律
}

type cachedProfile struct {
	profile Profile   // 解析并验证后的大师选股配置
	modTime time.Time // 读取该配置文件时的修改时间
}

// ProfileLoader 按大师目录读取 radar.json 并基于文件修改时间自动热更新；缺失时返回通用均衡默认配置。
type ProfileLoader struct {
	mastersDir string                   // 各大师独立配置的根目录
	mu         sync.Mutex               // 保护已载入配置缓存
	cache      map[string]cachedProfile // 以大师标识索引的配置缓存
}

// NewProfileLoader 创建绑定指定大师配置根目录的热加载器。
func NewProfileLoader(mastersDir string) *ProfileLoader {
	return &ProfileLoader{
		mastersDir: mastersDir,
		cache:      map[string]cachedProfile{},
	}
}

// Load 读取指定大师的最新 radar.json 配置；若文件被修改则自动重新加载无需重启服务。
func (l *ProfileLoader) Load(masterID string) Profile {
	if l == nil || l.mastersDir == "" || masterID == "" {
		return DefaultProfile()
	}
	path := filepath.Join(l.mastersDir, masterID, "radar.json")
	info, err := os.Stat(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("检查大师看板配置失败，回退默认策略", "master", masterID, "error", err)
		}
		return DefaultProfile()
	}

	l.mu.Lock()
	if cached, ok := l.cache[masterID]; ok && cached.modTime.Equal(info.ModTime()) {
		p := cached.profile
		l.mu.Unlock()
		return p
	}
	l.mu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		slog.Warn("读取大师看板配置失败，回退默认策略", "master", masterID, "error", err)
		return DefaultProfile()
	}
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		slog.Warn("解析大师看板配置失败，回退默认策略", "master", masterID, "error", err)
		return DefaultProfile()
	}
	normalizeProfile(&p)

	l.mu.Lock()
	l.cache[masterID] = cachedProfile{profile: p, modTime: info.ModTime()}
	l.mu.Unlock()
	slog.Info("大师看板策略已加载", "master", masterID, "tracks", len(p.Tracks), "sources", len(p.Sources))
	return p
}

func normalizeProfile(p *Profile) {
	if len(p.Sources) == 0 {
		p.Sources = []string{"zt_pool", "hot_sectors", "amount_top", "main_flow_top"}
	}
	if len(p.Tracks) == 0 {
		p.Tracks = DefaultProfile().Tracks
	}
	for i := range p.Tracks {
		if p.Tracks[i].Quota <= 0 {
			p.Tracks[i].Quota = 5
		}
	}
}

// DefaultProfile 返回面向未单独配置 radar.json 的新大师的通用均衡多维选股策略。
func DefaultProfile() Profile {
	return Profile{
		Version:      "default",
		StyleSummary: "均衡兼顾主线强弱、量价结构、主力资金流与趋势支撑的通用多维选股配置。",
		Sources:      []string{"zt_pool", "zb_pool", "strong_pool", "hot_sectors", "amount_top", "main_flow_top"},
		HardFilters: HardFilters{
			ExcludeST:           true,
			MinEstDailyAmountYi: 2.0,
			MinTurnoverPct:      1.5,
			MinPctChg:           -7.0,
			MaxPctChg:           21.0,
		},
		Tracks: []TrackConfig{
			{
				ID:               "mainline_core",
				Name:             "主线核心",
				Description:      "处于领涨板块前排且资金聚焦的活跃核心标的。",
				Quota:            6,
				IdealTurnoverMin: 4.0,
				IdealTurnoverMax: 22.0,
				IdealPctMin:      2.0,
				IdealPctMax:      15.0,
				Weights: map[string]float64{
					"sector_rank_score":           0.25,
					"relative_strength_vs_sector": 0.25,
					"main_fund_flow":              0.25,
					"intraday_vwap_strength":      0.25,
				},
			},
			{
				ID:               "trend_strength",
				Name:             "趋势量价",
				Description:      "均线结构健康、量能温和放大且走势强于大盘的趋势标的。",
				Quota:            6,
				IdealTurnoverMin: 2.0,
				IdealTurnoverMax: 15.0,
				IdealPctMin:      -2.0,
				IdealPctMax:      8.0,
				Weights: map[string]float64{
					"ma_trend_structure":         0.30,
					"est_volume_ratio_5d":        0.25,
					"relative_strength_vs_index": 0.25,
					"valuation_score":            0.20,
				},
			},
		},
		KnowledgeQueries: []string{"大盘 情绪 主线 趋势 量价 风控"},
		AIGuidance:       "结合自身投资思想体系客观评估每只候选标的与自选股，明确给出观察/确认/回避结论及风控边界。",
	}
}
