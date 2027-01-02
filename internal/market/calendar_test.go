package market

import (
	"strings"
	"testing"
	"time"
)

func TestResolveMarketClockAcrossPhases(t *testing.T) {
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	// 2027-01-01（周五元旦）休市，2027-01-02（周六）休市，下一个交易日为 2027-01-04（周一）。
	calendar := []string{"2026-12-30", "2026-12-31", "2027-01-04", "2027-01-05"}

	cases := []struct {
		name           string
		now            time.Time
		wantTradingDay bool
		wantOpen       bool
		wantPhase      string
		wantLatest     string
		wantNext       string
		rawToNormalize string
		wantNormalized string
	}{
		{
			name:           "周六休市日",
			now:            time.Date(2027, 1, 2, 11, 3, 0, 0, tz),
			wantTradingDay: false,
			wantOpen:       false,
			wantPhase:      "非交易日休市",
			wantLatest:     "2026-12-31",
			wantNext:       "2027-01-04",
			rawToNormalize: "2027-01-02",
			wantNormalized: "2026-12-31",
		},
		{
			name:           "法定节假日盘中时段不应误判为盘中实时",
			now:            time.Date(2027, 1, 1, 10, 30, 0, 0, tz),
			wantTradingDay: false,
			wantOpen:       false,
			wantPhase:      "非交易日休市",
			wantLatest:     "2026-12-31",
			wantNext:       "2027-01-04",
			rawToNormalize: "2027-01-01",
			wantNormalized: "2026-12-31",
		},
		{
			name:           "交易日盘前未开市",
			now:            time.Date(2027, 1, 4, 8, 30, 0, 0, tz),
			wantTradingDay: true,
			wantOpen:       false,
			wantPhase:      "盘前未开市",
			wantLatest:     "2026-12-31",
			wantNext:       "2027-01-04",
			rawToNormalize: "2027-01-04",
			wantNormalized: "2026-12-31",
		},
		{
			name:           "交易日盘中实时",
			now:            time.Date(2027, 1, 4, 10, 30, 0, 0, tz),
			wantTradingDay: true,
			wantOpen:       true,
			wantPhase:      "盘中实时",
			wantLatest:     "2027-01-04",
			wantNext:       "2027-01-05",
			rawToNormalize: "2027-01-04",
			wantNormalized: "2027-01-04",
		},
		{
			name:           "交易日盘后收盘",
			now:            time.Date(2027, 1, 4, 15, 30, 0, 0, tz),
			wantTradingDay: true,
			wantOpen:       true,
			wantPhase:      "盘后收盘",
			wantLatest:     "2027-01-04",
			wantNext:       "2027-01-05",
			rawToNormalize: "2027-01-04",
			wantNormalized: "2027-01-04",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock := ResolveMarketClock(tc.now, calendar)
			if !clock.CalendarVerified ||
				clock.IsTradingDay != tc.wantTradingDay ||
				clock.IsCurrentTradingDayOpen() != tc.wantOpen ||
				clock.MarketPhase != tc.wantPhase ||
				clock.LatestTradingDay != tc.wantLatest ||
				clock.NextTradingDay != tc.wantNext {
				t.Fatalf("时钟解析不符: got=%+v", clock)
			}
			if got := clock.NormalizeTradeDate(tc.rawToNormalize); got != tc.wantNormalized {
				t.Fatalf("日期校准不符: raw=%s got=%s want=%s", tc.rawToNormalize, got, tc.wantNormalized)
			}
		})
	}
}

func TestMarketClockPromptHeaderMarksHolidayClearly(t *testing.T) {
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	clock := ResolveMarketClock(
		time.Date(2027, 1, 2, 13, 18, 0, 0, tz),
		[]string{"2026-12-31", "2027-01-04"},
	)
	header := clock.FormatPromptHeader()
	for _, want := range []string{"2027-01-02 13:18（周六）", "非交易日休市", "2026-12-31", "2027-01-04"} {
		if !strings.Contains(header, want) {
			t.Fatalf("提示词时间头缺少关键锚点 %q: %s", want, header)
		}
	}
}
