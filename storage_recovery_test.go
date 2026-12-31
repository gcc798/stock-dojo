package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
	"stock-dojo/internal/tsstore"
)

func TestStoppedDatabaseBackupCanBeRestored(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	sqlitePath := filepath.Join(dir, "knowledge.sqlite3")
	duckPath := filepath.Join(dir, "market.duckdb")
	db, err := store.Open(ctx, sqlitePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ts, err := tsstore.Open(ctx, duckPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()

	// runID 恢复测试使用的看板版本ID，date 测试使用的固定交易日，code 固定测试标的代码
	const runID, date, code = "restore-run", "2026-12-29", "600000"
	rec := knowledge.RadarReportRecord{ID: runID, MasterID: knowledge.DefaultMasterID, TradeDate: date,
		Mode: "ai", CapturedAt: date + " 10:00:00", ReportJSON: "{}", CreatedNS: time.Now().UnixNano()}
	n := store.RadarNotification{ID: "restore-notification", TradeDate: date, MasterID: rec.MasterID, Code: code,
		Recipient: "ou_test", Message: "fixture", ExpiresNS: time.Now().Add(time.Hour).UnixNano()}
	if err := db.SaveRadarReview(ctx, rec, []store.RadarNotification{n}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateRadarNotification(ctx, n.ID, "sent", time.Now()); err != nil {
		t.Fatal(err)
	}
	traceStart := time.Now()
	ts.SaveLLMTraceAsync(tsstore.LLMTrace{TraceID: "restore-trace", Scene: "chat", CreatedNS: traceStart.UnixNano()}, nil)
	points := []market.IntradayPoint{{Minute: "09:30", Price: 10}}
	if _, _, err := ts.SaveIntradaySeries(ctx, date, map[string]tsstore.IntradaySeries{code: {Source: "tencent", IntervalMinutes: 1, Points: points}}); err != nil {
		t.Fatal(err)
	}
	if err := ts.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	copyFile := func(source string) string {
		t.Helper()
		body, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		target := source + ".restored"
		if err := os.WriteFile(target, body, 0600); err != nil {
			t.Fatal(err)
		}
		return target
	}
	restored, err := store.Open(ctx, copyFile(sqlitePath))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	report, err := restored.LatestRadarReport(ctx, rec.MasterID)
	if err != nil || report.ID != runID {
		t.Fatalf("恢复后的看板版本异常: %+v %v", report, err)
	}
	sent, err := restored.LastRadarNotificationSent(ctx, n.Recipient)
	if err != nil || sent.IsZero() {
		t.Fatalf("恢复后未保留飞书已发送记录: %v %v", sent, err)
	}

	restoredTS, err := tsstore.Open(ctx, copyFile(duckPath))
	if err != nil {
		t.Fatal(err)
	}
	defer restoredTS.Close()
	series, err := restoredTS.QueryIntradayPoints(ctx, date, code)
	if err != nil || len(series) != 1 || series[0].Price != 10 {
		t.Fatalf("恢复后分时序列异常: %+v %v", series, err)
	}
	_, exists, err := restoredTS.GetLLMTraceDetail(ctx, "restore-trace")
	if err != nil || !exists {
		t.Fatalf("恢复后缺少已接收的异步追踪: %v %v", exists, err)
	}
}
