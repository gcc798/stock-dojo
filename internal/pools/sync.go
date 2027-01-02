package pools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

// maxLookbackCalendarDays 回溯有效交易日时允许扫描的自然日数
const maxLookbackCalendarDays = 30

// syncTaskTimeout 为单次在途三池同步任务的最大超时，避免首个调用方取消导致合并请求级联失败。
const syncTaskTimeout = 100 * time.Second

// SyncRecentPools 以最新非空涨停池为起点回溯四日，完整采集后原子发布视图。
func (s *Service) SyncRecentPools(ctx context.Context) error {
	job := s.syncTasks.DoChan("three_day_pools", func() (any, error) {
		taskCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncTaskTimeout)
		defer cancel()
		return nil, s.syncRecentPools(taskCtx)
	})
	select {
	case result := <-job:
		return result.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// syncRecentPools 补齐完整专题名单，再原子发布新的三日视图。
func (s *Service) syncRecentPools(ctx context.Context) error {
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
			items, fetched, err := s.loadPoolForSync(ctx, date, "zb", date == dates[0])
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
				items, fetched, err := s.loadPoolForSync(ctx, date, "zt", started && date == batch[0])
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
				items, _, err := s.loadPoolForSync(ctx, row.Date, "zt", true)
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

// loadPoolForSync 复用收盘历史快照，缺失或盘中暂存的名单通过行情源补齐。
func (s *Service) loadPoolForSync(ctx context.Context, date, kind string, refresh bool) ([]store.DailyTopicItem, bool, error) {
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
