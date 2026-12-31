package radar

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"stock-dojo/internal/pools"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

// ThreeDayPoolReader 是看板使用的三日票池只读接口。
type ThreeDayPoolReader interface {
	ListRollingPoolItems(context.Context, string) ([]store.RollingPoolItem, error)
	PoolTradingDates(context.Context) ([]string, error)
}

// PoolBadges 为轻量快刷和已保存的看板报告补入最新留存状态。
func (s *Service) PoolBadges(ctx context.Context) map[string]*pools.Badge {
	_, badges := s.readThreeDayPool(ctx)
	return badges
}

// readThreeDayPool 一次读取观察与归档信息，数据库不可用时保持看板正常扫描。
func (s *Service) readThreeDayPool(ctx context.Context) ([]store.RollingPoolItem, map[string]*pools.Badge) {
	if s.ThreeDayPools == nil {
		return nil, nil
	}
	items, err := s.ThreeDayPools.ListRollingPoolItems(ctx, "")
	if err != nil {
		slog.Warn("看板读取三日票池失败", "req_id", utils.RequestID(ctx))
		return nil, nil
	}
	dates, err := s.ThreeDayPools.PoolTradingDates(ctx)
	if err != nil {
		slog.Warn("看板读取三日票池交易日失败", "req_id", utils.RequestID(ctx))
		return nil, nil
	}
	badges := make(map[string]*pools.Badge, len(items))
	var active []store.RollingPoolItem
	for _, item := range items {
		if item.RiskWarning {
			continue
		}
		badges[item.Code] = &pools.Badge{
			Status: item.Status, RetentionDays: pools.RetentionDays(dates, item.FirstSeenDate),
			FirstSeenDate: item.FirstSeenDate, LastPoolDate: item.LastPoolDate, LastPoolTypes: item.LastPoolTypes,
		}
		if item.Status == store.PoolActive {
			active = append(active, item)
		}
	}
	slices.SortStableFunc(active, func(a, b store.RollingPoolItem) int {
		return strings.Compare(b.LastPoolDate, a.LastPoolDate)
	})
	return active, badges
}

func applyPoolBadges(cards []CandidateCard, badges map[string]*pools.Badge) {
	if badges == nil {
		return
	}
	for i := range cards {
		cards[i].ThreeDayPool = badges[cards[i].Code]
	}
}
