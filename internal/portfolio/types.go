package portfolio

import "context"

// AccountProfile 保存用户录入的实盘账户总资金与默认交易费率，用于仓位核算与券商同口径盈亏计算。
type AccountProfile struct {
	TotalCapital   float64 `json:"total_capital"`        // 账户总资金（元，0 表示暂未设置）
	CommissionRate float64 `json:"commission_rate"`      // 双向佣金费率（小数，默认 0.00025 即万分之 2.5）
	MinCommission  float64 `json:"min_commission"`       // 单笔最低佣金（元，默认 5 元）
	StampDutyRate  float64 `json:"stamp_duty_rate"`      // 卖出单边印花税率（小数，默认 0.0005 即千分之 0.5）
	UpdatedNS      int64   `json:"updated_ns,omitempty"` // 最近更新时间戳（纳秒）
}

// PositionTrade 表示用户录入的单笔股票买卖成交流水（精确到秒，支持税费记录、T+1 仓位核算与分时图打点）。
type PositionTrade struct {
	ID        string  `json:"id"`                   // 流水唯一标识
	Code      string  `json:"code"`                 // 6 位 A 股代码
	Name      string  `json:"name"`                 // 股票简称
	Side      string  `json:"side"`                 // 操作方向：buy（买入）/ sell（卖出）
	Lots      int     `json:"lots"`                 // 成交手数（1 手 = 100 股，正整数）
	Shares    int     `json:"shares"`               // 成交股数（Lots * 100）
	Price     float64 `json:"price"`                // 成交价格（元）
	Amount    float64 `json:"amount"`               // 成交金额（元，Shares * Price）
	Fee       float64 `json:"fee"`                  // 该笔交易税费（元，佣金 + 卖出印花税；0 时按账户默认费率估算）
	TradeTime string  `json:"trade_time"`           // 操作时间（YYYY-MM-DD HH:MM:SS）
	TradeDate string  `json:"trade_date"`           // 操作日期（YYYY-MM-DD，用于 T+1 与今日盈亏判定）
	IsInitial bool    `json:"is_initial,omitempty"` // 是否历史期初建仓（当日可直接卖出）
	Tag       string  `json:"tag,omitempty"`        // 可选交易标签（期初/试错/低吸/半路/打板/做T/止盈/止损）
	Note      string  `json:"note,omitempty"`       // 可选简短备注
	CreatedNS int64   `json:"created_ns,omitempty"` // 录入时间戳（纳秒）
}

// PositionSummary 汇总单只股票基于全部逐笔流水核算出的实时持仓、T+1 可用仓、双成本、今日盈亏与券商同口径摊薄盈亏。
type PositionSummary struct {
	Code          string          `json:"code"`                   // 6 位 A 股代码
	TotalLots     int             `json:"total_lots"`             // 当前剩余总持仓手数
	TotalShares   int             `json:"total_shares"`           // 当前剩余总持仓股数
	AvailableLots int             `json:"available_lots"`         // 今日可卖手数（T+1：昨日及之前买入剩余仓位）
	LockedLots    int             `json:"locked_lots"`            // 今日新买锁定手数（今日买入，下一交易日可卖）
	AvgCost       float64         `json:"avg_cost"`               // 持仓均价（当前剩余筹码加权买入均价，元）
	DilutedCost   float64         `json:"diluted_cost"`           // 摊薄成本（计入累计已实现盈亏与税费后的保本价，元）
	CostAmount    float64         `json:"cost_amount"`            // 当前剩余筹码均价成本总额（元）
	NetInvested   float64         `json:"net_invested"`           // 累计净投入成本（总买入 - 总卖出 + 总税费，元）
	MarketValue   float64         `json:"market_value"`           // 当前持仓市值（元）
	PositionPct   float64         `json:"position_pct"`           // 占账户总资金比例（%）
	UnrealizedPnL float64         `json:"unrealized_pnl"`         // 均价口径浮动盈亏（仅剩余筹码，元）
	UnrealizedPct float64         `json:"unrealized_pct"`         // 均价口径浮动盈亏比例（%）
	RealizedPnL   float64         `json:"realized_pnl"`           // 历史减仓/做T已实现价差盈亏（元）
	TotalFees     float64         `json:"total_fees"`             // 累计交易税费（佣金 + 印花税，元）
	TotalPnL      float64         `json:"total_pnl"`              // 券商同口径持仓盈亏（摊薄，含已实现与税费 = 市值 - 净投入，元）
	TotalPnLPct   float64         `json:"total_pnl_pct"`          // 券商同口径持仓盈亏比例（%）
	TodayPnL      float64         `json:"today_pnl"`              // 今日盈亏（相对昨收与今日买卖成交价，含今日税费，元）
	TradeCount    int             `json:"trade_count"`            // 累计记录笔数
	TodayTrades   []PositionTrade `json:"today_trades,omitempty"` // 当日逐笔买卖流水（用于分时图打点与买点复盘）
}

// Store 定义账户总资金与逐笔持仓交易流水的持久化契约。
type Store interface {
	GetAccountProfile(ctx context.Context) (AccountProfile, error)
	SaveAccountProfile(ctx context.Context, profile AccountProfile) (AccountProfile, error)
	ListPositionTrades(ctx context.Context, code string) ([]PositionTrade, error)
	AddPositionTrade(ctx context.Context, trade PositionTrade) (PositionTrade, error)
	UpdatePositionTrade(ctx context.Context, trade PositionTrade) (PositionTrade, error)
	DeletePositionTrade(ctx context.Context, id string) error
}
