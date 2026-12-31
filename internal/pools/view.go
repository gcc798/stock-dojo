package pools

import (
	"context"
	"slices"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
)

// PoolHit 表示单只股票在某个交易日命中的池类型。
type PoolHit struct {
	Date string `json:"date"` // 名单所属交易日
	Type string `json:"type"` // 涨停、炸板或断板的类型代码
}

// RollingView 组合人工留存资料、行情及近三日轨迹。
type RollingView struct {
	store.RollingPoolItem                   // 已保存的留存状态、日期及人工备注
	ListingBoard          string            `json:"listing_board"`   // 按证券代码推断的上市板块
	RetentionDays         int               `json:"retention_days"`  // 从首次入池日起的交易日数
	IsWatchlist           bool              `json:"is_watchlist"`    // 该证券是否已在自选列表
	Quote                 *market.PoolStock `json:"quote,omitempty"` // 与最新已发布票池同日的本地报价
	Shape                 Shape             `json:"shape"`           // 使用本地日K计算的形态指标
	Trajectory            []PoolHit         `json:"trajectory"`      // 近三日各次入池轨迹
}

// Overview 是三日工作台简报。日期倒序，数量按三日合并去重。
type Overview struct {
	BoardScope   BoardScope    `json:"board_scope"`    // 应用于统计和行列表的上市板块范围
	Dates        []string      `json:"dates"`          // 降序排列的有效交易日
	Counts       PoolCounts    `json:"counts"`         // 过滤后的各票池数量
	Rolling      []RollingView `json:"rolling"`        // 符合展示范围的留存行
	LastSyncedAt *time.Time    `json:"last_synced_at"` // 最后完整发布票池的时刻
}

// PoolCounts 表示四个工作台汇总数。
type PoolCounts struct {
	Active int `json:"active"` // 当前处于观察中的留存证券数
	ZT     int `json:"zt"`     // 窗口内按证券去重后的涨停数量
	ZB     int `json:"zb"`     // 窗口内按证券去重后的炸板数量
	DB     int `json:"db"`     // 窗口内按证券去重后的断板数量
}

// DailyView 是单日名单或近三日按代码合并的名单，指标取同一标的最近入池日。
type DailyView struct {
	store.DailyTopicItem                        // 最近命中日的原始入池记录
	ListingBoard         string                 `json:"listing_board"`     // 证券所属上市板块
	PoolTypes            []string               `json:"pool_types"`        // 该命中日同时命中的所有票池类型
	TradeDates           []string               `json:"trade_dates"`       // 当前查询范围内命中的交易日
	Trajectory           []PoolHit              `json:"trajectory"`        // 近三日和指定日期的入池轨迹
	Rolling              *store.RollingPoolItem `json:"rolling,omitempty"` // 已存在时对应的留存状态
	RetentionDays        int                    `json:"retention_days"`    // 按已确认交易日计算的留存天数
	IsWatchlist          bool                   `json:"is_watchlist"`      // 本地自选股列表是否已有该标的
}

// ReadOptions 控制本地读视图的板块和风险标的范围。
type ReadOptions struct {
	Board     BoardScope // 只读结果的上市板块范围
	IncludeST bool       // 是否一并查看归档中的风险警示标的
}

func (o ReadOptions) visibleHits(hits []store.DailyTopicItem) []store.DailyTopicItem {
	if o.IncludeST {
		return hits
	}
	return eligiblePoolHits(hits)
}

// Overview 按上市板块读取已发布数据，完整视图仅使用本地报价、日 K 和自选状态。
func (s *Service) Overview(ctx context.Context, summary bool, scope BoardScope) (Overview, error) {
	return s.ReadOverview(ctx, summary, ReadOptions{Board: scope})
}

// ReadOverview 查询已发布概览，允许显式查看原始风险警示记录。
func (s *Service) ReadOverview(ctx context.Context, summary bool, options ReadOptions) (Overview, error) {
	scope := options.Board
	dates, synced, err := s.Store.PoolDates(ctx)
	if err != nil {
		return Overview{}, err
	}
	overview := Overview{BoardScope: scope, Dates: dates[:min(windowDays, len(dates))], Rolling: []RollingView{}}
	if synced > 0 {
		at := time.Unix(0, synced).In(market.ShanghaiNow().Location())
		overview.LastSyncedAt = &at
	}
	items, err := s.Store.ListRollingPoolItems(ctx, "")
	if err != nil {
		return Overview{}, err
	}
	hits, err := s.Store.ListDailyTopicPool(ctx, overview.Dates, "")
	if err != nil {
		return Overview{}, err
	}
	items = slices.DeleteFunc(items, func(item store.RollingPoolItem) bool {
		return !scope.includes(item.Code) || item.RiskWarning && !options.IncludeST
	})
	hits = slices.DeleteFunc(options.visibleHits(hits), func(hit store.DailyTopicItem) bool {
		return !scope.includes(hit.Code)
	})
	overview.Counts = countPools(items, hits)
	if summary || len(items) == 0 {
		return overview, nil
	}
	watching, err := s.watchCodes(ctx)
	if err != nil {
		return Overview{}, err
	}
	calendar, err := s.Store.PoolTradingDates(ctx)
	if err != nil {
		return Overview{}, err
	}
	codes := make([]string, 0, len(items))
	bars := make(map[string][]market.DailyBar, len(items))
	for _, item := range items {
		codes = append(codes, item.Code)
		if history, err := s.Store.GetRecentBars(ctx, item.Code, 20); err == nil {
			bars[item.Code] = history
		}
	}
	quotes, err := s.Store.LoadQuotes(ctx, codes)
	if err != nil {
		return Overview{}, err
	}
	for code, quote := range quotes {
		if len(dates) == 0 || quote.SourceAt.IsZero() || quote.SourceAt.In(market.ShanghaiNow().Location()).Format(time.DateOnly) != dates[0] {
			delete(quotes, code)
		}
	}
	traces := buildTrajectory(hits)
	for _, item := range items {
		view := RollingView{
			RollingPoolItem: item, ListingBoard: listingBoard(item.Code), RetentionDays: RetentionDays(calendar, item.FirstSeenDate),
			IsWatchlist: watching[item.Code], Trajectory: traces[item.Code],
		}
		quote := quotes[item.Code]
		if quote.Price > 0 {
			view.Quote = &quote
		}
		view.Shape = computeShape(bars[item.Code], view.Quote, item.LastPoolDate, calendar)
		overview.Rolling = append(overview.Rolling, view)
	}
	return overview, ctx.Err()
}

func countPools(items []store.RollingPoolItem, hits []store.DailyTopicItem) PoolCounts {
	var counts PoolCounts
	unique := map[string]map[string]bool{"zt": {}, "zb": {}, "db": {}}
	for _, row := range hits {
		unique[row.PoolType][row.Code] = true
	}
	for _, item := range items {
		if item.Status == store.PoolActive {
			counts.Active++
		}
	}
	counts.ZT, counts.ZB, counts.DB = len(unique["zt"]), len(unique["zb"]), len(unique["db"])
	return counts
}

func buildTrajectory(items []store.DailyTopicItem) map[string][]PoolHit {
	traces := make(map[string][]PoolHit)
	for _, item := range items {
		traces[item.Code] = append(traces[item.Code], PoolHit{Date: item.TradeDate, Type: item.PoolType})
	}
	return traces
}

// Daily 按上市板块读取本地单日或近三日合并明细，并标注同日断板与炸板重叠。
func (s *Service) Daily(ctx context.Context, date, kind string, scope BoardScope) ([]DailyView, error) {
	return s.ReadDaily(ctx, date, kind, ReadOptions{Board: scope})
}

// ReadDaily 查询本地归档明细，风险记录仅在显式开启时显示。
func (s *Service) ReadDaily(ctx context.Context, date, kind string, options ReadOptions) ([]DailyView, error) {
	dates, _, err := s.Store.PoolDates(ctx)
	if err != nil {
		return nil, err
	}
	window := dates[:min(windowDays, len(dates))]
	tradeDates := window
	if date != "all" {
		tradeDates = []string{date}
		if !slices.Contains(window, date) {
			window = append(slices.Clone(window), date)
		}
	}
	hits, err := s.Store.ListDailyTopicPool(ctx, window, "")
	if err != nil {
		return nil, err
	}
	rolling, err := s.Store.ListRollingPoolItems(ctx, "")
	if err != nil {
		return nil, err
	}
	watching, err := s.watchCodes(ctx)
	if err != nil {
		return nil, err
	}
	calendar, err := s.Store.PoolTradingDates(ctx)
	if err != nil {
		return nil, err
	}
	hits = options.visibleHits(hits)
	byCode := make(map[string]store.RollingPoolItem, len(rolling))
	for _, item := range rolling {
		byCode[item.Code] = item
	}

	indices := map[string]int{}
	traces := buildTrajectory(hits)
	out := []DailyView{}
	for _, hit := range hits {
		if hit.PoolType != kind || !options.Board.includes(hit.Code) || byCode[hit.Code].RiskWarning && !options.IncludeST || !slices.Contains(tradeDates, hit.TradeDate) {
			continue
		}
		if idx, exists := indices[hit.Code]; exists {
			out[idx].TradeDates = append(out[idx].TradeDates, hit.TradeDate)
			continue
		}
		item := DailyView{
			DailyTopicItem: hit, ListingBoard: listingBoard(hit.Code), Trajectory: traces[hit.Code], TradeDates: []string{hit.TradeDate},
			IsWatchlist: watching[hit.Code],
		}
		for _, poolKind := range []string{"zt", "zb", "db"} {
			if slices.Contains(traces[hit.Code], PoolHit{Date: hit.TradeDate, Type: poolKind}) {
				item.PoolTypes = append(item.PoolTypes, poolKind)
			}
		}
		// 交集在两个 Tab 下都可辨认，断板标签由实际差集决定。
		if slices.Contains(item.PoolTypes, "zb") {
			item.IsBrokenBoard = true
		}
		if saved, ok := byCode[hit.Code]; ok {
			item.Rolling = &saved
			item.RetentionDays = RetentionDays(calendar, saved.FirstSeenDate)
		}
		indices[hit.Code] = len(out)
		out = append(out, item)
	}
	return out, nil
}

func (s *Service) watchCodes(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if s.Watchlist == nil {
		return out, nil
	}
	items, err := s.Watchlist.ListWatchlist(ctx)
	for _, item := range items {
		out[item.Code] = true
	}
	return out, err
}
