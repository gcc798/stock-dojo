package portfolio

import (
	"math"
	"slices"
	"strings"
)

// A 股手数与默认税费口径常量（默认万分之 2.5 佣金、单笔最低 5 元、卖出单边千分之 0.5 印花税）。
const (
	// SharesPerLot 一手A股的股数
	SharesPerLot = 100
	// DefaultCommissionRate 缺少账户配置时的默认佣金费率
	DefaultCommissionRate = 0.00025
	// DefaultMinCommission 单笔默认最低佣金，单位元
	DefaultMinCommission = 5.0
	// DefaultStampDutyRate 默认印花税费率
	DefaultStampDutyRate = 0.0005
)

// DefaultAccountProfile 返回附带默认 A 股税费口径的账户配置。
func DefaultAccountProfile() AccountProfile {
	return AccountProfile{
		CommissionRate: DefaultCommissionRate,
		MinCommission:  DefaultMinCommission,
		StampDutyRate:  DefaultStampDutyRate,
	}
}

// NormalizeAccountProfile 补齐缺失的默认费率并规整数值精度（允许用户显式将佣金/印花税设为 0 时使用负数才回退默认值；全零历史行按默认费率填充）。
func NormalizeAccountProfile(p AccountProfile) AccountProfile {
	if p.CommissionRate <= 0 && p.MinCommission <= 0 && p.StampDutyRate <= 0 {
		p.CommissionRate = DefaultCommissionRate
		p.MinCommission = DefaultMinCommission
		p.StampDutyRate = DefaultStampDutyRate
	}
	if p.CommissionRate < 0 {
		p.CommissionRate = DefaultCommissionRate
	}
	if p.MinCommission < 0 {
		p.MinCommission = DefaultMinCommission
	}
	if p.StampDutyRate < 0 {
		p.StampDutyRate = DefaultStampDutyRate
	}
	return p
}

// EstimateTradeFee 按账户费率估算单笔成交的税费（元）：双向佣金（含最低起步）+ 卖出单边印花税。
func EstimateTradeFee(side string, amount float64, profile AccountProfile) float64 {
	if amount <= 0 {
		return 0
	}
	cfg := NormalizeAccountProfile(profile)
	comm := roundPortfolio(max(cfg.MinCommission, amount*cfg.CommissionRate), 2)
	stamp := 0.0
	if strings.EqualFold(strings.TrimSpace(side), "sell") {
		stamp = roundPortfolio(amount*cfg.StampDutyRate, 2)
	}
	return roundPortfolio(comm+stamp, 2)
}

// ComputePositionSummary 按时间顺序回放单只股票的逐笔买卖流水，计算 T+1 可用仓位、双成本、今日盈亏与券商同口径摊薄盈亏（含税费）。
func ComputePositionSummary(
	code string,
	trades []PositionTrade,
	tradeDate string,
	currentPrice, prevClose float64,
	profile AccountProfile,
) *PositionSummary {
	if len(trades) == 0 {
		return nil
	}
	cfg := NormalizeAccountProfile(profile)
	ordered := slices.Clone(trades)
	slices.SortFunc(ordered, func(a, b PositionTrade) int {
		if c := strings.Compare(a.TradeTime, b.TradeTime); c != 0 {
			return c
		}
		if a.CreatedNS != b.CreatedNS {
			if a.CreatedNS < b.CreatedNS {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})

	var (
		priorAvailShares int
		todayBuyShares   int
		priorCloseShares int
		avgCost          float64
		realizedPnL      float64
		totalBuyAmt      float64
		totalSellAmt     float64
		totalFees        float64
		todayTrades      []PositionTrade
		todayDeltaPnL    float64
	)

	// 1：按时间先后逐笔回放买入与卖出，维护 T+1 可用份额、加权均价、累计税费与当日操作影响。
	for _, tr := range ordered {
		shares := tr.Shares
		if shares <= 0 && tr.Lots > 0 {
			shares = tr.Lots * SharesPerLot
		}
		if shares <= 0 || tr.Price <= 0 {
			continue
		}
		amt := tr.Amount
		if amt <= 0 {
			amt = float64(shares) * tr.Price
		}
		side := strings.ToLower(strings.TrimSpace(tr.Side))
		fee := tr.Fee
		if fee <= 0 {
			fee = EstimateTradeFee(side, amt, cfg)
		}
		totalFees += fee

		tDate := tr.TradeDate
		if tDate == "" && len(tr.TradeTime) >= 10 {
			tDate = tr.TradeTime[:10]
		}
		isToday := tradeDate != "" && tDate == tradeDate && !tr.IsInitial
		if isToday {
			cp := tr
			cp.Fee = fee
			todayTrades = append(todayTrades, cp)
		}

		if side == "sell" {
			totalSellAmt += amt
			heldBefore := priorAvailShares + todayBuyShares
			if heldBefore <= 0 {
				continue
			}
			sellShares := min(shares, heldBefore)
			realizedPnL += (tr.Price - avgCost) * float64(sellShares)
			if priorAvailShares >= sellShares {
				priorAvailShares -= sellShares
			} else {
				rem := sellShares - priorAvailShares
				priorAvailShares = 0
				todayBuyShares = max(0, todayBuyShares-rem)
			}
			if !isToday {
				priorCloseShares = max(0, priorCloseShares-sellShares)
			} else if currentPrice > 0 {
				// 当日卖出份额：从“昨收持有到今收”中替换为“昨收持有到卖出价”，并扣除卖出税费。
				todayDeltaPnL += float64(sellShares)*(tr.Price-currentPrice) - fee
			}
			if priorAvailShares+todayBuyShares == 0 {
				avgCost = 0
			}
			continue
		}

		// 默认按买入处理：更新加权均价，区分昨日底仓与今日新买锁仓。
		totalBuyAmt += amt
		heldBefore := priorAvailShares + todayBuyShares
		newTotal := heldBefore + shares
		if newTotal > 0 {
			avgCost = (float64(heldBefore)*avgCost + float64(shares)*tr.Price) / float64(newTotal)
		}
		if isToday {
			todayBuyShares += shares
			if currentPrice > 0 {
				todayDeltaPnL += float64(shares)*(currentPrice-tr.Price) - fee
			}
		} else {
			priorAvailShares += shares
			priorCloseShares += shares
		}
	}

	// 2：汇总剩余持仓、双成本（均价 / 含税费摊薄成本）、今日盈亏与券商同口径持仓盈亏。
	totalShares := priorAvailShares + todayBuyShares
	netInvested := totalBuyAmt - totalSellAmt + totalFees
	summary := &PositionSummary{
		Code:          code,
		TotalShares:   totalShares,
		TotalLots:     totalShares / SharesPerLot,
		AvailableLots: priorAvailShares / SharesPerLot,
		LockedLots:    todayBuyShares / SharesPerLot,
		AvgCost:       roundPortfolio(avgCost, 3),
		NetInvested:   roundPortfolio(netInvested, 2),
		RealizedPnL:   roundPortfolio(realizedPnL, 2),
		TotalFees:     roundPortfolio(totalFees, 2),
		TradeCount:    len(ordered),
		TodayTrades:   todayTrades,
	}

	if totalShares > 0 {
		costAmt := float64(totalShares) * avgCost
		summary.CostAmount = roundPortfolio(costAmt, 2)
		summary.DilutedCost = roundPortfolio(netInvested/float64(totalShares), 3)
		if currentPrice > 0 {
			mv := float64(totalShares) * currentPrice
			summary.MarketValue = roundPortfolio(mv, 2)
			summary.UnrealizedPnL = roundPortfolio(mv-costAmt, 2)
			if costAmt > 0 {
				summary.UnrealizedPct = roundPortfolio((mv-costAmt)/costAmt*100, 2)
			}
			summary.TotalPnL = roundPortfolio(mv-netInvested, 2)
			if netInvested > 0 {
				summary.TotalPnLPct = roundPortfolio(summary.TotalPnL/netInvested*100, 2)
			}
			if cfg.TotalCapital > 0 {
				summary.PositionPct = roundPortfolio(mv/cfg.TotalCapital*100, 2)
			}
		} else if cfg.TotalCapital > 0 {
			summary.PositionPct = roundPortfolio(costAmt/cfg.TotalCapital*100, 2)
		}
	} else {
		summary.TotalPnL = roundPortfolio(realizedPnL-totalFees, 2)
	}

	if currentPrice > 0 && prevClose > 0 {
		summary.TodayPnL = roundPortfolio(float64(priorCloseShares)*(currentPrice-prevClose)+todayDeltaPnL, 2)
	}
	return summary
}

func roundPortfolio(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	pow := math.Pow10(digits)
	return math.Round(v*pow) / pow
}
