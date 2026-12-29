// Package market 提供 A 股本地静态码表缓存、AI 别名核验回写与盘中/盘后免费多维行情快照。
package market

import "context"

// StockInfo 保存持久化在本地 SQLite 中的股票静态与半静态信息，避免重复询问模型。
type StockInfo struct {
	Code      string   `json:"code"`                 // 6 位 A 股代码（如 300750）
	Market    string   `json:"market"`               // 交易所前缀：sh（沪市）/ sz（深市）/ bj（北交所）
	Name      string   `json:"name"`                 // 正式 A 股简称（如宁德时代）
	Aliases   []string `json:"aliases,omitempty"`    // 历史学过的俗称或简称别名列表（如“宁王”）
	Industry  string   `json:"industry,omitempty"`   // 所属行业名称
	Concepts  []string `json:"concepts,omitempty"`   // 核心题材概念标签列表
	Profile   string   `json:"profile,omitempty"`    // 一句话静态主营与题材定位画像
	UpdatedNS int64    `json:"updated_ns,omitempty"` // 本地记录最近更新纳秒时间戳
}

// DailyBar 表示单日收盘 K 线（已收盘交易日永久缓存在本地 SQLite）。
type DailyBar struct {
	TradeDate string  `json:"trade_date"` // 交易日期（YYYY-MM-DD）
	Open      float64 `json:"open"`       // 开盘价（元）
	Close     float64 `json:"close"`      // 收盘价（元）
	High      float64 `json:"high"`       // 最高价（元）
	Low       float64 `json:"low"`        // 最低价（元）
	Volume    float64 `json:"volume"`     // 成交量（手）
	Amount    float64 `json:"amount"`     // 成交额（元）
	PctChg    float64 `json:"pct_chg"`    // 涨跌幅（%）
	Turnover  float64 `json:"turnover"`   // 换手率（%）
}

// LiveQuote 表示当日最新行情（盘中实时或盘后收盘）。
type LiveQuote struct {
	Price       float64 `json:"price"`        // 最新价或收盘价（元）
	PrevClose   float64 `json:"prev_close"`   // 昨日收盘价（元）
	Open        float64 `json:"open"`         // 今日开盘价（元）
	High        float64 `json:"high"`         // 今日最高价（元）
	Low         float64 `json:"low"`          // 今日最低价（元）
	PctChg      float64 `json:"pct_chg"`      // 当日涨跌幅（%）
	OpenPct     float64 `json:"open_pct"`     // 开盘涨跌幅（%）
	HighPct     float64 `json:"high_pct"`     // 日内最高涨跌幅（%）
	LowPct      float64 `json:"low_pct"`      // 日内最低涨跌幅（%）
	Turnover    float64 `json:"turnover"`     // 当日换手率（%）
	VolumeRatio float64 `json:"volume_ratio"` // 当日量比
	AmountYi    float64 `json:"amount_yi"`    // 当日成交额（亿元）
	TradeDate   string  `json:"trade_date"`   // 对应交易日期（YYYY-MM-DD）
}

// IntradaySummary 概括当日分时节奏特征（高开低走、触板炸板、冲高回落、早午盘强弱等）。
type IntradaySummary struct {
	PointsCount         int     `json:"points_count"`           // 采集到的分钟分时点数量
	LimitUpPct          float64 `json:"limit_up_pct"`           // 该标的涨停幅度阈值（5 / 10 / 20 / 30%）
	HitLimitUp          bool    `json:"hit_limit_up"`           // 盘中是否触及涨停价
	BrokenLimitUp       bool    `json:"broken_limit_up"`        // 是否触及涨停后炸板回落
	PullbackFromHighPct float64 `json:"pullback_from_high_pct"` // 最新价较日内最高点的回撤百分点
	ReboundFromLowPct   float64 `json:"rebound_from_low_pct"`   // 最新价较日内最低点的反弹百分点
	Summary             string  `json:"summary"`                // 一句话分时走势节奏摘要
}

// IndexQuote 表示主要宽基指数当日表现。
type IndexQuote struct {
	Code     string  `json:"code"`      // 指数代码（如 000001）
	Name     string  `json:"name"`      // 指数名称（如上证指数）
	Price    float64 `json:"price"`     // 当前点位或收盘点位
	PctChg   float64 `json:"pct_chg"`   // 当日涨跌幅（%）
	AmountYi float64 `json:"amount_yi"` // 当日成交额（亿元）
}

// MarketBreadth 汇总当日全市场涨停、跌停、炸板与连板高度等情绪指标。
type MarketBreadth struct {
	TradeDate        string   `json:"trade_date"`             // 对应交易日期（YYYY-MM-DD）
	LimitUpCount     int      `json:"limit_up_count"`         // 全市场涨停家数
	BrokenBoardCount int      `json:"broken_board_count"`     // 全市场炸板家数
	LimitDownCount   int      `json:"limit_down_count"`       // 全市场跌停家数
	BrokenRatePct    float64  `json:"broken_rate_pct"`        // 炸板率（%）
	MaxConsecutive   int      `json:"max_consecutive"`        // 当日市场最高连板高度
	HighLeaders      []string `json:"high_leaders,omitempty"` // 最高连板代表个股及板块标签
	TotalAmountYi    float64  `json:"total_amount_yi"`        // 沪深两市合计成交额（亿元）
}

// SectorQuote 表示个股所属行业或概念板块当日涨跌。
type SectorQuote struct {
	Code   string  `json:"code"`    // 板块代码
	Name   string  `json:"name"`    // 行业或概念板块名称
	PctChg float64 `json:"pct_chg"` // 板块当日涨跌幅（%）
}

// DragonTigerItem 记录近期龙虎榜上榜明细。
type DragonTigerItem struct {
	TradeDate   string  `json:"trade_date"`    // 上榜交易日期（YYYY-MM-DD）
	Reason      string  `json:"reason"`        // 上榜异动原因说明
	NetBuyWan   float64 `json:"net_buy_wan"`   // 龙虎榜净买入金额（万元）
	BuyTotalWan float64 `json:"buy_total_wan"` // 龙虎榜买入总额（万元）
}

// NewsItem 记录近期个股公告或财经资讯标题。
type NewsItem struct {
	Title       string `json:"title"`        // 公告或资讯标题
	PublishedAt string `json:"published_at"` // 发布日期或时间
	Kind        string `json:"kind"`         // 信息类别：公告 / 资讯
}

// StockSnapshot 是完整的多维盘面快照，用于知识库联动、第一人称推演和前端折叠核验。
type StockSnapshot struct {
	CapturedAt   string            `json:"captured_at"`            // 快照采集时间（上海时间 YYYY-MM-DD HH:MM）
	SessionState string            `json:"session_state"`          // 交易时段状态：集合竞价 / 盘中实时 / 午间休市 / 盘后收盘
	Stock        StockInfo         `json:"stock"`                  // 个股基础代码与静态画像
	Quote        LiveQuote         `json:"quote"`                  // 个股当日实时或收盘行情
	Intraday     *IntradaySummary  `json:"intraday,omitempty"`     // 当日分时节奏摘要（可选）
	RecentBars   []DailyBar        `json:"recent_bars,omitempty"`  // 近 20 个交易日 K 线序列
	Indices      []IndexQuote      `json:"indices,omitempty"`      // 主要宽基指数当日表现
	Breadth      *MarketBreadth    `json:"breadth,omitempty"`      // 全市场涨停/炸板/连板情绪池（可选）
	Sectors      []SectorQuote     `json:"sectors,omitempty"`      // 所属行业与概念板块当日表现
	DragonTiger  []DragonTigerItem `json:"dragon_tiger,omitempty"` // 近期龙虎榜记录
	News         []NewsItem        `json:"news,omitempty"`         // 近期公告与资讯催化
	Features     []string          `json:"features,omitempty"`     // 自动提炼的盘面特征标签（供联动检索知识库）
	Missing      []string          `json:"missing,omitempty"`      // 本次拉取缺失的数据维度清单（严禁模型编造）
	SourceNote   string            `json:"source_note"`            // 行情数据来源与免责声明
}

// RegistryStore 定义本地股票码表与历史日 K 缓存的存储契约。
type RegistryStore interface {
	GetStock(ctx context.Context, code string) (StockInfo, error)
	FindStockByNameOrAlias(ctx context.Context, query string) (StockInfo, error)
	ListStocks(ctx context.Context) ([]StockInfo, error)
	UpsertStock(ctx context.Context, info StockInfo) error
	AddStockAlias(ctx context.Context, code, alias string) error
	GetRecentBars(ctx context.Context, code string, limit int) ([]DailyBar, error)
	SaveDailyBars(ctx context.Context, code string, bars []DailyBar) error
}
