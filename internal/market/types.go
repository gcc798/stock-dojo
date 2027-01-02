package market

import (
	"context"
	"strings"
	"time"
)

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
	Volume      float64   `json:"volume,omitempty"`      // 行情源归一化后保留的成交量
	Source      string    `json:"source,omitempty"`      // 用于展示和核对的报价来源
	SourceAt    time.Time `json:"source_at,omitzero"`    // 行情源提供的报价时刻
	ReceivedAt  time.Time `json:"received_at,omitzero"`  // 本系统成功收到报价的时刻
	TimeStatus  string    `json:"time_status,omitempty"` // 当前时段、较早时段、滞后或时点未确认
	BatchTime   bool      `json:"batch_time,omitempty"`  // 源时刻是否来自整批响应
	Price       float64   `json:"price"`                 // 最新价或收盘价（元）
	PrevClose   float64   `json:"prev_close"`            // 昨日收盘价（元）
	Open        float64   `json:"open"`                  // 今日开盘价（元）
	High        float64   `json:"high"`                  // 今日最高价（元）
	Low         float64   `json:"low"`                   // 今日最低价（元）
	PctChg      float64   `json:"pct_chg"`               // 当日涨跌幅（%）
	OpenPct     float64   `json:"open_pct"`              // 开盘涨跌幅（%）
	HighPct     float64   `json:"high_pct"`              // 日内最高涨跌幅（%）
	LowPct      float64   `json:"low_pct"`               // 日内最低涨跌幅（%）
	Turnover    float64   `json:"turnover"`              // 当日换手率（%）
	VolumeRatio float64   `json:"volume_ratio"`          // 当日量比
	AmountYi    float64   `json:"amount_yi"`             // 当日成交额（亿元）
	TradeDate   string    `json:"trade_date"`            // 对应交易日期（YYYY-MM-DD）
}

// IntradayPoint 表示当日单分钟分时采样点，用于计算分时均价（VWAP）与落库 DuckDB 时序分析。
type IntradayPoint struct {
	Minute   string  `json:"minute"`    // 采样时刻（HH:MM）
	Price    float64 `json:"price"`     // 当分钟最新价（元）
	AvgPrice float64 `json:"avg_price"` // 当分钟分时均价 VWAP（元）
	Volume   float64 `json:"volume"`    // 当分钟成交量（手）
	Amount   float64 `json:"amount"`    // 当分钟成交额（元）
	PctChg   float64 `json:"pct_chg"`   // 较昨收涨跌幅（%）
}

// IntradaySummary 概括当日分时节奏特征（高开低走、触板炸板、冲高回落、早午盘强弱等）。
type IntradaySummary struct {
	Source              string  `json:"source,omitempty"`           // 提供该分时序列的行情源
	IntervalMinutes     int     `json:"interval_minutes,omitempty"` // 相邻采样点的标称分钟粒度，零表示未知
	TradeDate           string  `json:"trade_date,omitempty"`       // 行情源明确给出的分时交易日
	PointsCount         int     `json:"points_count"`               // 采集到的分钟分时点数量
	LimitUpPct          float64 `json:"limit_up_pct"`               // 该标的涨停幅度阈值（5 / 10 / 20 / 30%）
	HitLimitUp          bool    `json:"hit_limit_up"`               // 盘中是否触及涨停价
	BrokenLimitUp       bool    `json:"broken_limit_up"`            // 是否触及涨停后炸板回落
	PullbackFromHighPct float64 `json:"pullback_from_high_pct"`     // 最新价较日内最高点的回撤百分点
	ReboundFromLowPct   float64 `json:"rebound_from_low_pct"`       // 最新价较日内最低点的反弹百分点
	VWAP                float64 `json:"vwap,omitempty"`             // 最新分时均价（元）
	AboveVWAPPct        float64 `json:"above_vwap_pct"`             // 最新价偏离分时均价的百分比（正值为均价上方强势）
	Summary             string  `json:"summary"`                    // 一句话分时走势节奏摘要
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
	CapturedAt   string                    `json:"captured_at"`            // 快照采集时间（上海时间 YYYY-MM-DD HH:MM）
	SessionState string                    `json:"session_state"`          // 交易时段状态：集合竞价 / 盘中实时 / 午间休市 / 盘后收盘
	Stock        StockInfo                 `json:"stock"`                  // 个股基础代码与静态画像
	Quote        LiveQuote                 `json:"quote"`                  // 个股当日实时或收盘行情
	Intraday     *IntradaySummary          `json:"intraday,omitempty"`     // 当日分时节奏摘要（可选）
	RecentBars   []DailyBar                `json:"recent_bars,omitempty"`  // 近 20 个交易日 K 线序列
	Indices      []IndexQuote              `json:"indices,omitempty"`      // 主要宽基指数当日表现
	Breadth      *MarketBreadth            `json:"breadth,omitempty"`      // 全市场涨停/炸板/连板情绪池（可选）
	Sectors      []SectorQuote             `json:"sectors,omitempty"`      // 所属行业与概念板块当日表现
	DragonTiger  []DragonTigerItem         `json:"dragon_tiger,omitempty"` // 近期龙虎榜记录
	News         []NewsItem                `json:"news,omitempty"`         // 近期公告与资讯催化
	Features     []string                  `json:"features,omitempty"`     // 自动提炼的盘面特征标签（供联动检索知识库）
	Missing      []string                  `json:"missing,omitempty"`      // 本次拉取缺失的数据维度清单（严禁模型编造）
	Provenance   map[string]DataProvenance `json:"provenance,omitempty"`   // 各核心数据块的来源、时间与质量溯源元数据
	SourceNote   string                    `json:"source_note"`            // 行情数据来源与免责声明
}

// PoolStock 描述从市场级榜单、涨停池或板块前排中召回的单只候选标的实时客观字段。
type PoolStock struct {
	Volume        float64   `json:"volume,omitempty"`         // 成交量，含义和单位由报价来源决定
	QuoteSource   string    `json:"quote_source,omitempty"`   // 价格及主要价量字段的来源
	MetricsSource string    `json:"metrics_source,omitempty"` // 用于补齐附加指标的行情来源
	SourceAt      time.Time `json:"source_at,omitzero"`       // 提供报价的上游时刻
	ReceivedAt    time.Time `json:"received_at,omitzero"`     // 成功接收该次报价的时刻
	BatchTime     bool      `json:"batch_time,omitempty"`     // 源时刻是否为批次时间而非单股成交时点
	TradeDate     string    `json:"trade_date,omitempty"`     // 经交易日历校准后的行情归属交易日（YYYY-MM-DD）

	Code              string   `json:"code"`                          // 6 位 A 股代码
	Market            string   `json:"market"`                        // 交易所前缀：sh / sz / bj
	Name              string   `json:"name"`                          // 股票简称
	Price             float64  `json:"price"`                         // 最新价（元）
	PrevClose         float64  `json:"prev_close"`                    // 昨收价（元）
	Open              float64  `json:"open"`                          // 今开价（元）
	High              float64  `json:"high"`                          // 日内最高价（元）
	Low               float64  `json:"low"`                           // 日内最低价（元）
	PctChg            float64  `json:"pct_chg"`                       // 当日涨跌幅（%）
	OpenPct           float64  `json:"open_pct"`                      // 开盘涨跌幅（%）
	Turnover          float64  `json:"turnover"`                      // 当日换手率（%）
	VolumeRatio       float64  `json:"volume_ratio"`                  // 当日量比
	AmountYi          float64  `json:"amount_yi"`                     // 当日成交额（亿元）
	MarketCapYi       float64  `json:"market_cap_yi,omitempty"`       // 流通市值（亿元）
	PE                float64  `json:"pe,omitempty"`                  // 动态市盈率
	MainFlowWan       float64  `json:"main_flow_wan,omitempty"`       // 当日主力资金净流入（万元）
	Industry          string   `json:"industry,omitempty"`            // 所属行业名称
	SectorName        string   `json:"sector_name,omitempty"`         // 命中的最强题材或行业板块名
	TopicReason       string   `json:"topic_reason,omitempty"`        // 涨停池提供的完整题材原因
	ConsecutiveBoards int      `json:"consecutive_boards,omitempty"`  // 当前连续涨停板数
	SealAmountYi      float64  `json:"seal_amount_yi,omitempty"`      // 涨停封板资金（亿元）
	OrderImbalancePct float64  `json:"order_imbalance_pct,omitempty"` // 五档买卖盘口委比（%，正值代表买盘占优）
	FirstSealTime     string   `json:"first_seal_time,omitempty"`     // 首次封板时间（HH:MM:SS）
	BrokenCount       int      `json:"broken_count,omitempty"`        // 当日炸板次数
	IsST              bool     `json:"is_st,omitempty"`               // 行情源明确标记为风险警示
	IsLimitUp         bool     `json:"is_limit_up,omitempty"`         // 当前是否封住涨停
	IsBrokenBoard     bool     `json:"is_broken_board,omitempty"`     // 当前是否处于炸板状态
	YesterdayLimitUp  bool     `json:"yesterday_limit_up,omitempty"`  // 昨日是否涨停（用于接力与溢价观察）
	Sources           []string `json:"sources,omitempty"`             // 召回来源池标签（如 zt_pool / hot_sectors / watchlist）
}

// HasRiskWarning 识别行情源风险标记及股票简称的 ST、*ST、退市整理标记。
func (s PoolStock) HasRiskWarning() bool {
	name := strings.ToUpper(strings.TrimSpace(s.Name))
	return s.IsST || strings.HasPrefix(name, "ST") || strings.HasPrefix(name, "*ST") ||
		strings.HasPrefix(name, "SST") || strings.HasPrefix(name, "S*ST") ||
		strings.HasPrefix(name, "退市") || strings.HasSuffix(name, "退")
}

// HotSector 表示当日全市场领涨或资金聚焦的行业/概念主线板块。
type HotSector struct {
	Code         string  `json:"code"`                  // 板块代码（如 BK0475）
	Name         string  `json:"name"`                  // 板块名称
	Kind         string  `json:"kind"`                  // 板块类别：industry（行业）/ concept（概念）
	PctChg       float64 `json:"pct_chg"`               // 当日涨跌幅（%）
	MainFlowYi   float64 `json:"main_flow_yi"`          // 主力资金净流入（亿元）
	LimitUpCount int     `json:"limit_up_count"`        // 统计到的板块涨停家数
	LeaderCode   string  `json:"leader_code,omitempty"` // 领涨股代码
	LeaderName   string  `json:"leader_name,omitempty"` // 领涨股名称
	LeaderPctChg float64 `json:"leader_pct_chg"`        // 领涨股涨跌幅（%）
}

// WatchlistItem 保存用户主动加入看板跟踪的自选股或持仓标的信息。
type WatchlistItem struct {
	Code      string  `json:"code"`                 // 6 位 A 股代码
	Market    string  `json:"market"`               // 交易所前缀：sh / sz / bj
	Name      string  `json:"name"`                 // 股票简称
	Status    string  `json:"status"`               // 跟踪状态：watching（观察中）/ holding（已持仓）
	CostPrice float64 `json:"cost_price,omitempty"` // 可选：持仓成本价（元）
	EntryNote string  `json:"entry_note,omitempty"` // 可选：关注或买入逻辑备注
	AddedNS   int64   `json:"added_ns,omitempty"`   // 加入时间戳（纳秒）
	UpdatedNS int64   `json:"updated_ns,omitempty"` // 最近更新时间戳（纳秒）
}

// StockAnomaly 表示同花顺扶摇返回的个股当日异动解读，一句话解释涨跌驱动逻辑。
type StockAnomaly struct {
	Code     string   `json:"code"`               // 6 位 A 股代码
	TagName  string   `json:"tag_name,omitempty"` // 异动标签（如涨停/大涨/快速拉升）
	Content  string   `json:"content"`            // 当日异动解读正文
	Keywords []string `json:"keywords,omitempty"` // 异动关键词列表
}

// LadderStock 表示连板天梯中某一板位的单只涨停个股。
type LadderStock struct {
	Code        string `json:"code"`                   // 6 位 A 股代码
	Name        string `json:"name"`                   // 股票简称
	BoardNum    int    `json:"board_num"`              // 连板高度（2/3/4/5/6/7+）
	SealNextDay *bool  `json:"seal_nextday,omitempty"` // 次日是否晋级封板（最新一日为 nil）
}

// LadderTier 表示同一连板高度下的股票梯队（用于顶部紧凑连板天梯可视化）。
type LadderTier struct {
	BoardNum int           `json:"board_num"` // 连板高度（7 表示 7 板及以上）
	Label    string        `json:"label"`     // 展示标签（如“5板”、“7板+”）
	Count    int           `json:"count"`     // 该高度个股数量
	Stocks   []LadderStock `json:"stocks"`    // 该高度代表股票列表
}

// LadderHeightPoint 记录近 N 个交易日的每日最高连板高度，用于观察情绪高度趋势。
type LadderHeightPoint struct {
	Date      string `json:"date"`       // 交易日（YYYY-MM-DD）
	MaxBoard  int    `json:"max_board"`  // 当日最高连板高度
	HighCount int    `json:"high_count"` // 当日 2 板及以上连板总数
}

// LimitUpLadder 汇总当日连板天梯结构与近期连板高度演进。
type LimitUpLadder struct {
	TradeDate    string              `json:"trade_date"`              // 天梯对应的最新交易日（YYYY-MM-DD）
	MaxBoard     int                 `json:"max_board"`               // 当前最高连板高度
	Tiers        []LadderTier        `json:"tiers"`                   // 按高度从高到低排列的连板梯队
	RecentHeight []LadderHeightPoint `json:"recent_height,omitempty"` // 近 10 个交易日最高连板高度序列
}

// AbnormalMonitorItem 表示交易所当前的严重异动或重点监控风险标的信息。
type AbnormalMonitorItem struct {
	Code        string `json:"code"`                 // 6 位 A 股代码
	Name        string `json:"name,omitempty"`       // 股票简称
	MonitorType int    `json:"monitor_type"`         // 原始类型码（1/2 为严重异动，其余为重点监控）
	Label       string `json:"label"`                // 展示标签（严重异动 / 重点监控）
	StartDate   string `json:"start_date,omitempty"` // 监控开始日期（YYYY-MM-DD）
	EndDate     string `json:"end_date,omitempty"`   // 监控结束日期（YYYY-MM-DD，可为空）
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

// WatchlistStore 定义用户自选股与持仓跟踪列表的持久化契约。
type WatchlistStore interface {
	ListWatchlist(ctx context.Context) ([]WatchlistItem, error)
	UpsertWatchlist(ctx context.Context, item WatchlistItem) (WatchlistItem, error)
	DeleteWatchlist(ctx context.Context, code string) error
}
