package radar

import (
	"time"

	"stock-dojo/internal/infra"
	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/portfolio"
)

// RefreshRequest 描述前端触发一次实战看板刷新时的入参。
type RefreshRequest struct {
	RequireCurrent bool   // 自动采集仅发布日期与必要大盘数据均有效的快照
	RequestID      string // 链路日志 req_id
	MasterID       string // 当前选中的大师 ID
	Mode           string // fast（纯客观 0 Token 快刷）/ ai（客观盘面 + 当前大师深度思想研判）
	SessionMode    string // 时段视角：auto（自动识别）/ auction（竞价）/ morning（早盘9:30-10:15）/ intraday（盘中）/ closed（盘后复盘）
}

// RefreshTiming 透明呈现本次刷新各阶段的真实耗时与缓存命中情况，便于盘中观察与持续优化。
type RefreshTiming struct {
	Wave1MS        int64 `json:"wave1_ms"`         // 全市场种子池 + 板块 + 自选批量报价耗时（ms）
	FilterMS       int64 `json:"filter_ms"`        // 0 Token 规则硬过滤与初排耗时（ms）
	Wave2MS        int64 `json:"wave2_ms"`         // 协程池补齐分时与日 K 缓存耗时（ms）
	DuckDBMS       int64 `json:"duckdb_ms"`        // DuckDB 批量落库分时与快照耗时（ms）
	AIMS           int64 `json:"ai_ms"`            // 大师知识检索与结构化研判耗时（ms，fast 模式为 0）
	TotalMS        int64 `json:"total_ms"`         // 端到端总耗时（ms）
	SeedCount      int   `json:"seed_count"`       // 本轮拉取并去重后的全市场种子股票数
	CandidateCount int   `json:"candidate_count"`  // 筛出的客观候选标的数
	WatchlistCount int   `json:"watchlist_count"`  // 参与同步跟踪的自选股数
	DailyCacheHits int   `json:"daily_cache_hits"` // 本地 SQLite 历史日 K 0ms 命中数
	IntradayPoints int   `json:"intraday_points"`  // 本轮写入 DuckDB 的分钟分时点总数
}

// SparkPoint 表示用于前端原生 SVG 迷你分时图渲染的抽样分时点（保持 JSON 轻量化）。
type SparkPoint struct {
	Minute string  `json:"m"`           // 时刻（HH:MM）
	Price  float64 `json:"p"`           // 当分钟价格（元）
	VWAP   float64 `json:"v,omitempty"` // 当分钟分时均价（元）
	PctChg float64 `json:"c"`           // 较昨收涨跌幅（%）
}

// SessionGuide 面向不同看盘时段（尤其是 09:15-10:15 黄金早盘）给出自适应操作节奏提示，并支持用户手动切换视角。
type SessionGuide struct {
	Mode           string   `json:"mode"`            // 用户选择的模式：auto / auction / morning / intraday / closed
	EffectivePhase string   `json:"effective_phase"` // 实际生效时段：auction / morning / intraday / closed
	PhaseLabel     string   `json:"phase_label"`     // 中文时段名（如“早盘黄金1小时 09:30-10:15”）
	Headline       string   `json:"headline"`        // 一句话看盘核心指令
	Tips           []string `json:"tips"`            // 2~3 条可立刻照做的看盘要点
}

// AccountOverview 汇总用户账户总资金、总仓位占比、今日盈亏、券商同口径持仓盈亏与建议仓位上限对比。
type AccountOverview struct {
	TotalCapital       float64             `json:"total_capital"`        // 用户录入的账户总资金（元）
	TotalMarketValue   float64             `json:"total_market_value"`   // 当前持仓总市值（元）
	AvailableCash      float64             `json:"available_cash"`       // 估算剩余可用现金（元）
	TotalPositionPct   float64             `json:"total_position_pct"`   // 当前总仓位占比（%）
	SuggestedMaxPct    float64             `json:"suggested_max_pct"`    // 大师按当前周期建议的总仓位上限（%）
	Overweight         bool                `json:"overweight"`           // 当前仓位是否超过大师建议上限
	TotalTodayPnL      float64             `json:"total_today_pnl"`      // 全部持仓合计今日盈亏（相对昨收与今日买卖，含今日税费，元）
	TotalDilutedPnL    float64             `json:"total_diluted_pnl"`    // 券商同口径持仓盈亏（摊薄，含同股已实现与税费，元）
	TotalUnrealizedPnL float64             `json:"total_unrealized_pnl"` // 均价口径持仓浮动盈亏（仅剩余筹码，元）
	TotalRealizedPnL   float64             `json:"total_realized_pnl"`   // 历史减仓/做T已实现价差盈亏（元）
	TotalFees          float64             `json:"total_fees"`           // 累计交易税费（佣金 + 印花税，元）
	HoldingCount       int                 `json:"holding_count"`        // 当前实际持仓标的数
	RiskFlags          *PortfolioRiskFlags `json:"risk_flags,omitempty"` // 单票/单板块集中度风险旗标与数据完整性披露
}

// ConcentrationRisk 描述单一标的或单一板块的集中度风险状态（数据不完整时诚实降级，绝不伪装正常）。
type ConcentrationRisk struct {
	Status       string  `json:"status"`                  // ok / warn / alert / unavailable
	TopName      string  `json:"top_name,omitempty"`      // 占比最高标的或板块名
	TopWeightPct float64 `json:"top_weight_pct"`          // 最高占比（%）
	ThresholdPct float64 `json:"threshold_pct,omitempty"` // 告警阈值（%）
	Reason       string  `json:"reason,omitempty"`        // 告警或不可用原因
}

// PortfolioRiskFlags 汇总账户级单票/单板块集中度风险与报价/分类完整性。
type PortfolioRiskFlags struct {
	SingleStock       ConcentrationRisk `json:"single_stock"`                  // 单一标的集中度风险（默认 30% 黄灯 / 40% 红灯）
	SingleSector      ConcentrationRisk `json:"single_sector"`                 // 单一板块/行业集中度风险（默认 45% 黄灯 / 60% 红灯）
	MissingPriceCount int               `json:"missing_price_count,omitempty"` // 缺失有效实时价的持仓标的数
	UnclassifiedCount int               `json:"unclassified_count,omitempty"`  // 缺失行业/板块分类的持仓标的数
}

// MasterMarketView 表示大师对当下大盘、情绪周期与主线题材阶段的综合定调。
type MasterMarketView struct {
	CycleStage      string   `json:"cycle_stage"`               // 周期标签（如：启动 / 发酵 / 高潮 / 分化 / 退潮 / 冰点 / 震荡）
	Stance          string   `json:"stance"`                    // 总体操作倾向（如：聚焦主线前排 / 轻仓试错 / 控仓防守）
	SuggestedMaxPct float64  `json:"suggested_max_pct"`         // 建议总仓位上限（%，0~80）
	ActionBoundary  string   `json:"action_boundary,omitempty"` // 一句话行动红线
	Summary         string   `json:"summary"`                   // 大师第一人称盘面总评
	MainlineNote    string   `json:"mainline_note"`             // 主线题材阶段与持续性判断
	NoBuyMode       bool     `json:"no_buy_mode,omitempty"`     // 宁缺毋滥标记：true 表示今日暂无高胜率新机会，不硬推
	NoBuyReason     string   `json:"no_buy_reason,omitempty"`   // 空仓观望或不硬推荐的大白话原因
	AvoidWarnings   []string `json:"avoid_warnings,omitempty"`  // 今日盘面高危避坑警示列表
	EvaluatedAt     string   `json:"evaluated_at,omitempty"`    // 最近一次大师重评生成时刻（快刷自动继承时保留）
	Fallback        bool     `json:"fallback"`                  // 是否由离线规则降级生成（未调用云端大模型）
}

// MasterVerdict 表示大师对单只候选股或自选股的结构化实战推演（绝不盲目喊单或虚构目标价）。
type MasterVerdict struct {
	Verdict         string `json:"verdict"`                    // focus（重点观察）/ watch（待确认）/ avoid（回避）/ hold（持有观察）/ reduce（警惕减仓）
	VerdictLabel    string `json:"verdict_label"`              // 中文结论标签
	StrategyTag     string `json:"strategy_tag"`               // 命中的大师战法名称
	Thesis          string `json:"thesis"`                     // 核心逻辑与市场地位判断（为什么看它/当前处境）
	ConfirmSignal   string `json:"confirm_signal"`             // 未持仓：可出手确认条件；已持仓：继续持有条件
	TrimSignal      string `json:"trim_signal,omitempty"`      // 已持仓专属：结合 T+1 可用仓位的止盈/减仓/做 T 提示
	InvalidSignal   string `json:"invalid_signal"`             // 未持仓：直接放弃条件；已持仓：防守止损红线
	RiskNote        string `json:"risk_note"`                  // 核心风险提示
	RawVerdict      string `json:"raw_verdict,omitempty"`      // 护栏前模型原始结论（仅触发护栏修正时有差异）
	GuardrailReason string `json:"guardrail_reason,omitempty"` // 交易时段或数据质量护栏介入原因
}

// ExplanationItem 表示单条结构化选股解释，显式区分客观观测（observed）与模型推演（inferred）。
type ExplanationItem struct {
	Code    string   `json:"code"`            // 稳定原因代码（如 factor_hit / three_day_pool / master_thesis / intraday_move / awaiting_evidence）
	Text    string   `json:"text"`            // 面向用户的清晰说明
	Source  string   `json:"source"`          // 证据来源（radar_factor / three_day_pool / realtime_quote / news / master_ai）
	Quality string   `json:"quality"`         // observed / inferred / unknown
	Value   *float64 `json:"value,omitempty"` // 可选观测数值（真实 0 原样保留）
}

// CardExplanations 将选股依据拆分为静态/结构原因（WhySelected）与新鲜时点催化（WhyNow）。
type CardExplanations struct {
	WhySelected []ExplanationItem `json:"why_selected,omitempty"`
	WhyNow      []ExplanationItem `json:"why_now,omitempty"`
}

// CandidateCard 表示看板上单只候选股或自选股的完整多维数据与大师研判卡片。
type CandidateCard struct {
	ThreeDayPool  *pools.Badge                `json:"three_day_pool,omitempty"` // 三日票池留存徽章
	Code          string                      `json:"code"`                     // 6 位 A 股代码
	Market        string                      `json:"market"`                   // 交易所前缀
	Name          string                      `json:"name"`                     // 股票简称
	TrackID       string                      `json:"track_id"`                 // 命中的大师赛道 ID（自选区可附带最优赛道）
	TrackName     string                      `json:"track_name"`               // 命中赛道中文名
	IsWatchlist   bool                        `json:"is_watchlist"`             // 是否在用户自选跟踪列表内
	WatchStatus   string                      `json:"watch_status,omitempty"`   // watching / holding
	CostPrice     float64                     `json:"cost_price,omitempty"`     // 持仓成本价（优先来自逐笔流水均价）
	ProfitPct     float64                     `json:"profit_pct,omitempty"`     // 相对成本价盈亏幅度（%）
	EntryNote     string                      `json:"entry_note,omitempty"`     // 用户记录的关注/入场逻辑
	Position      *portfolio.PositionSummary  `json:"position,omitempty"`       // 基于逐笔流水核算的 T+1 可用仓、双成本与实时盈亏
	SectorName    string                      `json:"sector_name,omitempty"`    // 所属行业或命中的主线题材名
	Price         float64                     `json:"price"`                    // 最新价（元）
	PrevClose     float64                     `json:"prev_close,omitempty"`     // 昨收价（元，用于 SVG 分时图零轴基线）
	PctChg        float64                     `json:"pct_chg"`                  // 当日涨跌幅（%）
	OpenPct       float64                     `json:"open_pct"`                 // 开盘涨跌幅（%）
	OpenPrice     float64                     `json:"open_price,omitempty"`     // 开盘价（元），缺失时不显示开盘涨跌幅
	Turnover      float64                     `json:"turnover"`                 // 当日换手率（%）
	AmountYi      float64                     `json:"amount_yi"`                // 当日成交额（亿元）
	EstDailyAmtYi float64                     `json:"est_daily_amt_yi"`         // 盘中折算预估全天成交额（亿元）
	EstVolRatio5D float64                     `json:"est_vol_ratio_5d"`         // 折算量能相对近 5 日均额倍数
	FiveDayPctChg float64                     `json:"five_day_pct_chg"`         // 近 5 日累计涨跌幅（%）
	MainFlowWan   float64                     `json:"main_flow_wan"`            // 主力资金净流入（万元）
	MarketCapYi   float64                     `json:"market_cap_yi"`            // 流通市值（亿元）
	PE            float64                     `json:"pe,omitempty"`             // 动态市盈率
	Consecutive   int                         `json:"consecutive,omitempty"`    // 当前连板高度
	SealAmountYi  float64                     `json:"seal_amount_yi,omitempty"` // 涨停封单额（亿元）
	Intraday      *market.IntradaySummary     `json:"intraday,omitempty"`       // 当日分时节奏摘要（含 VWAP 偏离）
	Sparkline     []SparkPoint                `json:"sparkline,omitempty"`      // 抽样分时序列（供前端轻量 SVG 迷你分时图渲染）
	Anomaly       *market.StockAnomaly        `json:"anomaly,omitempty"`        // 同花顺当日异动解读（一句话解释涨跌逻辑）
	Monitor       *market.AbnormalMonitorItem `json:"monitor,omitempty"`        // 交易所严重异动/重点监控红牌预警
	DragonTiger   []market.DragonTigerItem    `json:"dragon_tiger,omitempty"`   // 近期龙虎榜（ai 模式补拉）
	News          []market.NewsItem           `json:"news,omitempty"`           // 近期公告资讯（ai 模式补拉）
	Score         float64                     `json:"score"`                    // 动态多维客观综合分（0~100）
	Factors       []FactorScore               `json:"factors,omitempty"`        // 透明可解释的原子因子得分拆解
	Tags          []string                    `json:"tags,omitempty"`           // 盘面短特征标签
	Sources       []string                    `json:"sources,omitempty"`        // 召回来源池标签
	DataQuality   string                      `json:"data_quality,omitempty"`   // 该卡片输入数据质量（ok / partial / degraded）
	Explanations  *CardExplanations           `json:"explanations,omitempty"`   // 结构化选股解释（WhySelected vs WhyNow）
	Verdict       *MasterVerdict              `json:"verdict,omitempty"`        // 大师实战研判结论（ai 模式生成）
}

// TrackMeta 向前端暴露当前大师动态加载的战法赛道元数据。
type TrackMeta struct {
	ID          string `json:"id"`          // 赛道配置中的稳定标识
	Name        string `json:"name"`        // 界面展示的赛道名称
	Description string `json:"description"` // 该赛道对应的机会和规则说明
	Count       int    `json:"count"`       // 该赛道当前输出的候选数量
}

// Report 是单次实战看板刷新的完整结果结构（阶段 1 输出客观数据，阶段 2 补齐大师研判）。
type Report struct {
	ExternalVersions map[string]time.Time      `json:"external_versions,omitempty"` // 外部证据各数据类别的已发布时点
	ExternalEvidence []market.ExternalEvidence `json:"external_evidence,omitempty"` // 本轮研判使用的少量外部背景证据（金十/财联社/Yahoo 统一口径）
	RunID            string                    `json:"run_id"`                      // 本次扫描唯一标识
	MasterID         string                    `json:"master_id"`                   // 当前大师 ID
	MasterName       string                    `json:"master_name"`                 // 当前大师名称
	StyleSummary     string                    `json:"style_summary"`               // 当前大师选股风格说明
	Mode             string                    `json:"mode"`                        // fast / ai
	TradeDate        string                    `json:"trade_date"`                  // 交易日期（YYYY-MM-DD）
	CapturedAt       string                    `json:"captured_at"`                 // 采集时间（YYYY-MM-DD HH:MM:SS）
	SessionState     string                    `json:"session_state"`               // 集合竞价 / 盘中实时 / 午间休市 / 盘后收盘
	IntradayPending  bool                      `json:"intraday_pending,omitempty"`  // 尚未开始连续竞价
	SessionGuide     *SessionGuide             `json:"session_guide,omitempty"`     // 时段节奏指引（支持自动识别与手动切换）
	Account          *AccountOverview          `json:"account,omitempty"`           // 账户总资金、总仓位与建议上限对比
	Indices          []market.IndexQuote       `json:"indices"`                     // 四大宽基指数
	Breadth          *market.MarketBreadth     `json:"breadth,omitempty"`           // 全市场涨停/炸板/连板情绪池
	Ladder           *market.LimitUpLadder     `json:"ladder,omitempty"`            // 当日连板天梯与近期高度脉络
	HotSectors       []market.HotSector        `json:"hot_sectors"`                 // 当日热门主线板块排行
	Tracks           []TrackMeta               `json:"tracks"`                      // 当前大师的动态赛道清单
	Watchlist        []CandidateCard           `json:"watchlist"`                   // 用户自选与持仓跟踪区
	FocusCodes       []string                  `json:"focus_codes,omitempty"`       // 宁缺毋滥精选新机会代码（0~3 只，允许为空）
	Candidates       []CandidateCard           `json:"candidates"`                  // 初筛并排序后的全部客观观察池
	MarketView       *MasterMarketView         `json:"market_view,omitempty"`       // 大师盘面定调（阶段 2）
	Timing           RefreshTiming             `json:"timing"`                      // 各阶段耗时与缓存可观测数据
	APIMetrics       []infra.EndpointMetric    `json:"api_metrics,omitempty"`       // 第三方行情接口耗时快照
	Missing          []string                  `json:"missing,omitempty"`           // 本轮拉取降级/缺失的非核心数据源
	Disclaimer       string                    `json:"disclaimer"`                  // 合规与手动操作提示
}

// StreamEvent 表示 SSE 推送给前端的渐进事件。
type StreamEvent struct {
	Kind   string  // status / objective / done
	Stage  string  // wave1 / wave2 / ai
	Label  string  // 面向用户的中文进度说明
	Report *Report // 客观或完成阶段可携带的完整报告
}
