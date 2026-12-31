package pools

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
)

// windowDays 展示与留存归纳覆盖的交易日数
const windowDays = 3

// ErrRiskWarning 表示风险警示标的不能进入观察池或 AI 复核。
var ErrRiskWarning = errors.New("ST、*ST 及退市整理标的不纳入三日票池")

// Badge 提供看板直接展示的轻量留存信息。
type Badge struct {
	Status        string `json:"status"`          // 当前观察或淘汰状态
	RetentionDays int    `json:"retention_days"`  // 从首次入池起的已确认交易日数
	LastPoolTypes string `json:"last_pool_types"` // 最近一次入池的来源类型
	FirstSeenDate string `json:"first_seen_date"` // 首次入池的交易日
	LastPoolDate  string `json:"last_pool_date"`  // 最近一次命中的交易日
}

// RetentionDays 以已确认交易日计数，入池当日计一天。
func RetentionDays(dates []string, first string) int {
	count := 0
	for _, date := range dates {
		if date >= first {
			count++
		}
	}
	return count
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
		date        string // 该证券最近一次命中的交易日
		riskWarning bool   // 最近命中日是否有风险警示记录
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
		rolling store.RollingPoolItem // 待合并写入的留存记录
		types   map[string]bool       // 最近入池交易日命中的类型集合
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
