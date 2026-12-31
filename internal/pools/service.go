// Package pools 编排三日票池同步、留存状态与盘后形态复核。
package pools

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

const (
	windowDays              = 3
	maxLookbackCalendarDays = 30
)

// MarketSource 提供同步所需的日期、专题池和批量行情。
type MarketSource interface {
	FetchIndicesWithDate(context.Context) ([]market.IndexQuote, string, error)
	FetchTopicPoolByDate(context.Context, string, string) ([]market.PoolStock, error)
	FetchBatchQuotes(context.Context, []string) (map[string]market.PoolStock, error)
	FetchDailyBarsBatchFuyao(context.Context, []market.StockInfo, market.RegistryStore, string, bool) map[string][]market.DailyBar
	FetchDailyBarsCached(context.Context, market.StockInfo, market.RegistryStore, string, bool) ([]market.DailyBar, bool, error)
}

// Service 持有独立票池与行情依赖。同一实例只允许一次写入快照的同步任务。
type Service struct {
	Store     *store.Store
	Market    MarketSource
	Watchlist market.WatchlistStore
	AI        *Evaluator
	syncMu    sync.Mutex
}

// ErrSyncInProgress 表示已有并发同步请求正在处理。
var ErrSyncInProgress = errors.New("三日票池正在同步")

// ErrRiskWarning 表示风险警示标的不能进入观察池或 AI 复核。
var ErrRiskWarning = errors.New("ST、*ST 及退市整理标的不纳入三日票池")

// SyncRecentPools 以最新非空涨停池为起点回溯四日，完整采集后原子发布视图。
func (s *Service) SyncRecentPools(ctx context.Context) error {
	if !s.syncMu.TryLock() {
		return ErrSyncInProgress
	}
	defer s.syncMu.Unlock()

	// 1：利用指数日期定位最近市场会话，再以非空涨停名单认定有效交易日。
	now := market.ShanghaiNow()
	_, anchor, _ := s.Market.FetchIndicesWithDate(ctx)
	quoteDate := anchor
	if !store.ValidPoolDate(anchor) || anchor > now.Format(time.DateOnly) {
		anchor = now.Format(time.DateOnly)
		quoteDate = ""
	}
	dates, zt, writes, err := s.recentLimitUps(ctx, anchor)
	if err != nil {
		return err
	}

	// 2：并行补齐三个会话的炸板池。历史完整名单直接从 SQLite 读取。
	opened, _ := utils.RunBatch(ctx, utils.BatchOptions{Name: "pools_recent_zb", Workers: windowDays, Quiet: true},
		dates[:windowDays], func(date string, _ int) string { return date },
		func(ctx context.Context, date string) (store.DailyTopicSnapshot, error) {
			items, fetched, err := s.loadPool(ctx, date, "zb", date == dates[0])
			if fetched {
				return store.DailyTopicSnapshot{Date: date, Type: "zb", Items: items}, err
			}
			return store.DailyTopicSnapshot{Date: date, Items: items}, err
		})

	// 3：计算相邻日集合差，按行情日期回填后汇总三个交易日的轨迹。
	var viewSnapshots []store.DailyTopicSnapshot
	var details []store.DailyTopicSnapshot
	for i, date := range dates[:windowDays] {
		if opened[i].Err != nil {
			return opened[i].Err
		}
		zb := opened[i].Value
		if zb.Type != "" {
			writes = append(writes, zb)
		}
		viewSnapshots = append(viewSnapshots, store.DailyTopicSnapshot{Items: zt[i]}, zb)
		db := buildDiscontinued(date, zt[i+1], zt[i], zb.Items)
		historical, err := s.Store.HasClosedTopicPool(ctx, date, "db")
		if err != nil {
			return err
		}
		if i > 0 && historical && !hasChangedDate(writes, date) && !hasChangedDate(writes, dates[i+1]) {
			db, err = s.Store.ListDailyTopicPool(ctx, []string{date}, "db")
			if err != nil {
				return err
			}
		} else {
			details = append(details, store.DailyTopicSnapshot{Date: date, Type: "db", Items: db})
		}
		viewSnapshots = append(viewSnapshots, store.DailyTopicSnapshot{Items: db})
	}
	calendar, err := s.Store.PoolTradingDates(ctx)
	if err != nil {
		return err
	}
	calendar = append(calendar, dates...)
	if provider, ok := s.Market.(interface {
		FetchPoolTradingDates(context.Context) []string
	}); ok {
		calendarCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		calendar = append(calendar, provider.FetchPoolTradingDates(calendarCtx)...)
		cancel()
	}
	slices.Sort(calendar)
	details[0].TradingDates = slices.Compact(calendar)
	s.enrichSnapshots(ctx, dates[0], quoteDate, append(writes, details...))
	writes = append(writes, details...)

	// 4：全量发布本轮快照与去重留存汇总，取消或失败时保留上次成功视图。
	var window []store.DailyTopicItem
	for _, snapshot := range viewSnapshots {
		window = append(window, snapshot.Items...)
	}
	if err := s.Store.SavePoolSync(ctx, writes, summarizeWindow(eligiblePoolHits(window))); err != nil {
		return fmt.Errorf("保存三日票池: %w", err)
	}
	slog.Info("三日票池同步完成", "req_id", utils.RequestID(ctx), "date", dates[0], "hits", len(window))
	return nil
}

func hasChangedDate(snapshots []store.DailyTopicSnapshot, date string) bool {
	return slices.ContainsFunc(snapshots, func(snapshot store.DailyTopicSnapshot) bool { return snapshot.Date == date })
}

// recentLimitUps 依次消费并行回溯结果，周末和确认无数据的日期不占交易日窗口。
func (s *Service) recentLimitUps(ctx context.Context, anchor string) ([]string, [][]store.DailyTopicItem, []store.DailyTopicSnapshot, error) {
	start, err := time.Parse(time.DateOnly, anchor)
	if err != nil {
		return nil, nil, nil, err
	}
	var candidates []string
	for offset := range maxLookbackCalendarDays {
		day := start.AddDate(0, 0, -offset)
		if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
			candidates = append(candidates, day.Format(time.DateOnly))
		}
	}
	var dates []string
	var lists [][]store.DailyTopicItem
	var writes []store.DailyTopicSnapshot
	for len(candidates) > 0 {
		size := min(windowDays+1-len(dates), len(candidates))
		batch := candidates[:size]
		candidates = candidates[size:]
		started := len(dates) == 0
		results, _ := utils.RunBatch(ctx, utils.BatchOptions{Name: "pools_recent_zt", Workers: size, Quiet: true},
			batch, func(date string, _ int) string { return date },
			func(ctx context.Context, date string) (store.DailyTopicSnapshot, error) {
				items, fetched, err := s.loadPool(ctx, date, "zt", started && date == batch[0])
				kind := ""
				if fetched {
					kind = "zt"
				}
				return store.DailyTopicSnapshot{Date: date, Type: kind, Items: items}, err
			})
		for _, result := range results {
			if result.Err != nil {
				return nil, nil, nil, result.Err
			}
			row := result.Value
			if len(row.Items) == 0 {
				continue
			}
			if len(dates) == 0 && row.Type == "" {
				items, _, err := s.loadPool(ctx, row.Date, "zt", true)
				if err != nil {
					return nil, nil, nil, err
				}
				if len(items) == 0 {
					continue
				}
				row.Items, row.Type = items, "zt"
			}
			dates = append(dates, row.Date)
			lists = append(lists, row.Items)
			if row.Type != "" {
				writes = append(writes, row)
			}
			if len(dates) == windowDays+1 {
				return dates, lists, writes, nil
			}
		}
	}
	return nil, nil, nil, errors.New("近 30 个自然日内未取得四个有效交易日的涨停名单")
}

// loadPool 复用收盘历史快照，缺失或盘中暂存的名单通过行情源补齐。
func (s *Service) loadPool(ctx context.Context, date, kind string, refresh bool) ([]store.DailyTopicItem, bool, error) {
	if !refresh {
		exists, err := s.Store.HasClosedTopicPool(ctx, date, kind)
		if err != nil {
			return nil, false, err
		}
		if exists {
			items, err := s.Store.ListDailyTopicPool(ctx, []string{date}, kind)
			return items, false, err
		}
	}
	list, err := s.Market.FetchTopicPoolByDate(ctx, date, kind)
	if err != nil {
		return nil, false, err
	}
	items := make([]store.DailyTopicItem, 0, len(list))
	for _, item := range list {
		items = append(items, store.DailyTopicItem{
			PoolStock: item, TradeDate: date, PoolType: kind, Reason: item.TopicReason,
		})
	}
	return items, true, nil
}

// buildDiscontinued 精确计算前一交易日涨停名单减当日涨停名单，炸板交集保留双来源。
func buildDiscontinued(date string, previous, current, broken []store.DailyTopicItem) []store.DailyTopicItem {
	up := make(map[string]bool, len(current))
	for _, stock := range current {
		up[stock.Code] = true
	}
	open := make(map[string]store.DailyTopicItem, len(broken))
	for _, stock := range broken {
		open[stock.Code] = stock
	}
	items := make([]store.DailyTopicItem, 0, len(previous))
	for _, prev := range previous {
		if up[prev.Code] {
			continue
		}
		item := store.DailyTopicItem{
			TradeDate: date, PoolType: "db", PrevBoards: prev.ConsecutiveBoards, Reason: prev.Reason,
			PoolStock: market.PoolStock{
				Code: prev.Code, Market: prev.Market, Name: prev.Name, SectorName: prev.SectorName,
				IsST: prev.IsST, YesterdayLimitUp: true, Sources: []string{"db"},
			},
		}
		if zb, ok := open[prev.Code]; ok {
			if zb.Name != "" {
				item.Name = zb.Name
				item.IsST = zb.IsST
			}
			item.IsST = item.IsST || zb.IsST
			item.Price, item.PctChg, item.Turnover, item.AmountYi = zb.Price, zb.PctChg, zb.Turnover, zb.AmountYi
			item.BrokenCount = zb.BrokenCount
			item.IsBrokenBoard = true
			item.Sources = []string{"zb", "db"}
			if zb.Reason != "" {
				item.Reason = zb.Reason
			}
		}
		items = append(items, item)
	}
	return items
}

// eligiblePoolHits 在断板差集计算后筛选展示名单。同一最新入池日有风险标记时剔除该标的。
func eligiblePoolHits(items []store.DailyTopicItem) []store.DailyTopicItem {
	type latestHit struct {
		date        string
		riskWarning bool
	}
	latest := make(map[string]latestHit)
	for _, item := range items {
		hit := latest[item.Code]
		if item.TradeDate > hit.date {
			hit = latestHit{date: item.TradeDate}
		}
		if item.TradeDate == hit.date {
			hit.riskWarning = hit.riskWarning || item.HasRiskWarning()
			latest[item.Code] = hit
		}
	}
	return slices.DeleteFunc(items, func(item store.DailyTopicItem) bool {
		return latest[item.Code].riskWarning || item.HasRiskWarning()
	})
}

// summarizeWindow 留存首次和末次命中，多个来源按固定顺序写入。
func summarizeWindow(items []store.DailyTopicItem) []store.RollingPoolItem {
	type entry struct {
		rolling store.RollingPoolItem
		types   map[string]bool
	}
	byCode := make(map[string]entry)
	for _, stock := range items {
		record, ok := byCode[stock.Code]
		if !ok {
			record = entry{rolling: store.RollingPoolItem{Code: stock.Code, Market: stock.Market, Name: stock.Name, FirstSeenDate: stock.TradeDate, LastPoolDate: stock.TradeDate}, types: map[string]bool{}}
		}
		record.rolling.FirstSeenDate = min(record.rolling.FirstSeenDate, stock.TradeDate)
		if stock.TradeDate > record.rolling.LastPoolDate {
			record.rolling.LastPoolDate = stock.TradeDate
			record.types = map[string]bool{}
		}
		if stock.TradeDate == record.rolling.LastPoolDate {
			record.types[stock.PoolType] = true
		}
		if stock.PoolType == "zt" || stock.PoolType == "zb" {
			record.rolling.LatestReentryDate = max(record.rolling.LatestReentryDate, stock.TradeDate)
		}
		if stock.Reason != "" && record.rolling.Reason == "" {
			record.rolling.Reason = stock.Reason
		}
		if stock.SectorName != "" && record.rolling.SectorName == "" {
			record.rolling.SectorName = stock.SectorName
		}
		byCode[stock.Code] = record
	}
	out := make([]store.RollingPoolItem, 0, len(byCode))
	for _, record := range byCode {
		var types []string
		for _, kind := range []string{"zt", "zb", "db"} {
			if record.types[kind] {
				types = append(types, kind)
			}
		}
		record.rolling.LastPoolTypes = strings.Join(types, ",")
		out = append(out, record.rolling)
	}
	return out
}

// UpdateStatus 更新人工观察状态，或根据明确的历史快照纳入尚未登记的标的。
func (s *Service) UpdateStatus(ctx context.Context, code, status, reason string, note *string, date string) error {
	if status == store.PoolActive {
		items, err := s.Store.ListRollingPoolItems(ctx, "")
		if err != nil {
			return err
		}
		if slices.ContainsFunc(items, func(item store.RollingPoolItem) bool { return item.Code == code && item.RiskWarning }) {
			return ErrRiskWarning
		}
		dates, _, err := s.Store.PoolDates(ctx)
		if err != nil {
			return err
		}
		dates = dates[:min(windowDays, len(dates))]
		if date != "" && !slices.Contains(dates, date) {
			dates = append(dates, date)
		}
		hits, err := s.Store.ListDailyTopicPool(ctx, dates, "")
		if err != nil {
			return err
		}
		hits = slices.DeleteFunc(hits, func(item store.DailyTopicItem) bool { return item.Code != code })
		hadRequestedDay := slices.ContainsFunc(hits, func(item store.DailyTopicItem) bool { return item.TradeDate == date })
		hadHits := len(hits) > 0
		eligible := eligiblePoolHits(hits)
		if (hadHits && len(eligible) == 0) || (hadRequestedDay &&
			!slices.ContainsFunc(eligible, func(item store.DailyTopicItem) bool { return item.TradeDate == date })) {
			return ErrRiskWarning
		}
	}
	err := s.Store.SetRollingPoolStatus(ctx, code, status, reason, note)
	if !errors.Is(err, sql.ErrNoRows) || status != store.PoolActive || date == "" {
		return err
	}
	if err := s.Store.AddRollingFromDaily(ctx, code, date); err != nil {
		return err
	}
	return s.Store.SetRollingPoolStatus(ctx, code, status, reason, note)
}
