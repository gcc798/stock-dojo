package radar

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/utils"
)

func (s *Service) persistReport(ctx context.Context, report *Report) error {
	if s.RadarStore == nil {
		return nil
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("序列化看板快照: %w", err)
	}
	rec := knowledge.RadarReportRecord{
		ID: report.RunID, MasterID: report.MasterID, TradeDate: report.TradeDate,
		SessionState: report.SessionState, Mode: report.Mode, CapturedAt: report.CapturedAt,
		ReportJSON: string(raw), CreatedNS: time.Now().UnixNano(),
	}
	if report.Mode == "ai" && s.SaveReviewedReport != nil {
		return s.SaveReviewedReport(ctx, rec, report)
	}
	if err := s.RadarStore.SaveRadarReport(ctx, rec); err != nil {
		return fmt.Errorf("保存看板快照: %w", err)
	}
	return nil
}

func buildMarketSnapshotRow(r *Report, totalMS int64) tsstore.MarketSnapshotRow {
	row := tsstore.MarketSnapshotRow{
		RunID:        r.RunID,
		TradeDate:    r.TradeDate,
		CapturedAt:   r.CapturedAt,
		SessionState: r.SessionState,
		MasterID:     r.MasterID,
		Mode:         r.Mode,
		TotalMS:      totalMS,
	}
	for _, idx := range r.Indices {
		switch idx.Code {
		case "000001":
			row.SHPct = idx.PctChg
		case "399001":
			row.SZPct = idx.PctChg
		case "399006":
			row.CYBPct = idx.PctChg
		}
	}
	if b := r.Breadth; b != nil {
		row.TotalAmountYi = b.TotalAmountYi
		row.LimitUpCount = b.LimitUpCount
		row.BrokenCount = b.BrokenBoardCount
		row.LimitDownCnt = b.LimitDownCount
		row.BrokenRatePct = b.BrokenRatePct
		row.MaxLBC = b.MaxConsecutive
	}
	return row
}

func buildCandidateRows(r *Report) []tsstore.CandidateSnapshotRow {
	rows := make([]tsstore.CandidateSnapshotRow, 0, len(r.Watchlist)+len(r.Candidates))
	appendCard := func(c CandidateCard) {
		v := ""
		if c.Verdict != nil {
			v = c.Verdict.Verdict
		}
		rows = append(rows, tsstore.CandidateSnapshotRow{
			RunID:       r.RunID,
			TradeDate:   r.TradeDate,
			CapturedAt:  r.CapturedAt,
			MasterID:    r.MasterID,
			Code:        c.Code,
			Name:        c.Name,
			TrackID:     c.TrackID,
			IsWatchlist: c.IsWatchlist,
			Price:       c.Price,
			PctChg:      c.PctChg,
			EstVolRatio: c.EstVolRatio5D,
			Turnover:    c.Turnover,
			AmountYi:    c.AmountYi,
			MainFlowWan: c.MainFlowWan,
			Score:       c.Score,
			Verdict:     v,
		})
	}
	for _, c := range r.Watchlist {
		appendCard(c)
	}
	for _, c := range r.Candidates {
		appendCard(c)
	}
	return rows
}

// LatestReport 读取指定大师最近发布的原始报告，用于继续编排已有客观版本。
func (s *Service) LatestReport(ctx context.Context, masterID string) (*Report, error) {
	if s.RadarStore == nil {
		return nil, knowledge.ErrMissing
	}
	rec, err := s.RadarStore.LatestRadarReport(ctx, masterID)
	if err != nil {
		return nil, err
	}
	var report Report
	if err := json.Unmarshal([]byte(rec.ReportJSON), &report); err != nil {
		return nil, fmt.Errorf("解析看板快照: %w", err)
	}
	return &report, nil
}

// IsCurrent 判断客观行情是否属于当前交易日、未超出时效且具备所需的盘面数据。
func (r *Report) IsCurrent(now time.Time, maxAge time.Duration, requireIntraday bool) bool {
	captured, err := time.ParseInLocation("2006-01-02 15:04:05", r.CapturedAt, now.Location())
	return err == nil && r.TradeDate == now.Format(time.DateOnly) && !now.Before(captured) &&
		now.Sub(captured) <= maxAge && r.Breadth != nil && r.Breadth.TradeDate == r.TradeDate &&
		len(r.Indices) > 0 && (!requireIntraday || r.SessionState == "盘中实时")
}

// Tick 保留旧调用入口，只读取已发布快照并隐藏不适用于当前时段的分时。
func (s *Service) Tick(ctx context.Context, req RefreshRequest) (*Report, error) {
	if s.RadarStore == nil {
		return nil, knowledge.ErrMissing
	}
	master := s.Masters.Resolve(req.MasterID)
	report, err := s.LatestReport(ctx, master.ID)
	if err != nil {
		return nil, err
	}
	report.PrepareLiveIntraday(s.shanghaiNow())
	return report, nil
}

// recordObjectiveRun 写入分时、盘口和候选轨迹，写入失败时保留原有降级行为。
func (s *Service) recordObjectiveRun(ctx context.Context, report *Report, intradayBatch map[string]tsstore.IntradaySeries, requestID string, totalStart time.Time) (int64, int) {
	var duckdbMS int64
	var savedPoints int
	if s.TSStore != nil {
		pts, d1, err := s.TSStore.SaveIntradaySeries(ctx, report.TradeDate, intradayBatch)
		if err != nil {
			slog.Warn("DuckDB 写入分时失败", "req_id", requestID, "error", err)
		} else {
			savedPoints = pts
			duckdbMS += d1.Milliseconds()
		}
		if d2, err := s.TSStore.SaveRadarRun(ctx, buildMarketSnapshotRow(report, time.Since(totalStart).Milliseconds()), buildCandidateRows(report), s.MarketClient.Metrics().Snapshot()); err != nil {
			slog.Warn("DuckDB 写入看板轨迹失败", "req_id", requestID, "error", err)
		} else {
			duckdbMS += d2.Milliseconds()
		}
	}

	return duckdbMS, savedPoints
}

// recordReviewedVerdicts 更新已有客观版本的候选结论，保留采集版本及其轨迹。
func (s *Service) recordReviewedVerdicts(ctx context.Context, report *Report) {
	if s.TSStore != nil {
		verdicts := map[string]string{}
		for _, c := range report.Watchlist {
			if c.Verdict != nil {
				verdicts[c.Code] = c.Verdict.Verdict
			}
		}
		for _, c := range report.Candidates {
			if c.Verdict != nil {
				verdicts[c.Code] = c.Verdict.Verdict
			}
		}
		if err := s.TSStore.UpdateCandidateVerdicts(ctx, report.RunID, verdicts); err != nil {
			slog.Warn("DuckDB 回写大师结论失败", "req_id", utils.RequestID(ctx), "error", err)
		}
	}
}
