package market

import (
	"net/http"
	"strings"
	"testing"
)

func TestFreeSourcesMultiPeriodKlinesSinaCninfoAndComputedPools(t *testing.T) {
	c := NewClient()
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "fqkline/get") && strings.Contains(u, "month"):
				return jsonResponse(`{"code":0,"data":{"sh600519":{"qfqmonth":[["2026-11-30","1500","1550","1580","1490","12000"],["2026-12-31","1550","1627.5","1650","1540","15000"]]}}}`), nil
			case strings.Contains(u, "hq.sinajs.cn"):
				if req.Header.Get("Referer") != "https://finance.sina.com.cn/" {
					t.Errorf("新浪快照缺少合法 Referer: %q", req.Header.Get("Referer"))
				}
				return jsonResponse(`var hq_str_sz300750="宁德时代,210.00,200.00,220.00,222.00,208.00,220.00,220.01,1000000,215000000,5000,220.00,2000,219.99,1000,219.98,1000,219.97,1000,219.96,1000,220.01,1000,220.02,1000,220.03,1000,220.04,1000,220.05,2026-12-29,14:30:00,00";`), nil
			case strings.Contains(u, "cninfo.com.cn"):
				return jsonResponse(`{"announcements":[{"secCode":"300750","announcementTitle":"关于2026年度业绩预告的公告","announcementTime":1766966400000}]}`), nil
			case strings.Contains(u, "smartbox.gtimg.cn"):
				return jsonResponse(`v_hint="sz~300750~\u5b81\u5fb7\u65f6\u4ee3~ndsd~GP-A"`), nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: http.NoBody}, nil
			}
		}),
	})
	defer restore()

	// 1：验证多周期前复权月 K 线与数据溯源元数据。
	bars, prov, err := c.FetchKlines(t.Context(), StockInfo{Code: "600519", Market: "sh"}, PeriodMonth, 12)
	if err != nil || len(bars) != 2 || bars[1].PctChg != 5.0 || prov.Source != "tencent" || prov.Granularity != "1M" || prov.Quality != QualityOK {
		t.Fatalf("多周期月 K 解析或溯源异常: bars=%+v prov=%+v err=%v", bars, prov, err)
	}

	// 2：验证新浪批量快照与五档盘口委比/买一封单计算。
	sinaQuotes, err := c.fetchSinaBatchQuotes(t.Context(), []string{"300750"})
	if err != nil || len(sinaQuotes) != 1 || sinaQuotes[0].PctChg != 10.0 || sinaQuotes[0].OrderImbalancePct <= 0 || sinaQuotes[0].QuoteSource != "sina" {
		t.Fatalf("新浪快照五档解析异常: quotes=%+v err=%v", sinaQuotes, err)
	}

	// 3：验证巨潮资讯法定公告解析。
	notices, err := c.fetchCninfoNotices(t.Context(), StockInfo{Code: "300750", Market: "sz"})
	if err != nil || len(notices) != 1 || !strings.Contains(notices[0].Title, "业绩预告") {
		t.Fatalf("巨潮资讯公告解析异常: notices=%+v err=%v", notices, err)
	}

	// 4：验证腾讯搜索替代东财搜索。
	matches, err := c.SearchStock(t.Context(), "宁德")
	if err != nil || len(matches) != 1 || matches[0].Code != "300750" || matches[0].Name != "宁德时代" {
		t.Fatalf("腾讯标的搜索异常: matches=%+v err=%v", matches, err)
	}

	// 5：验证全市场快照自算涨停、炸板与跌停情绪池（覆盖主板 10%、创业板 20%、北交所 30%）。
	computed := ComputeTopicPoolsFromQuotes([]PoolStock{
		{Code: "600001", Market: "sh", Name: "主板涨停", PrevClose: 10.0, High: 11.0, Price: 11.0, PctChg: 10.0},
		{Code: "300001", Market: "sz", Name: "创业炸板", PrevClose: 10.0, High: 12.0, Price: 11.2, PctChg: 12.0},
		{Code: "830001", Market: "bj", Name: "北交跌停", PrevClose: 10.0, High: 10.0, Price: 7.0, PctChg: -30.0},
	}, "2026-12-29", []IndexQuote{{Code: "000001", AmountYi: 5000}, {Code: "399001", AmountYi: 6000}})
	if computed.Breadth.LimitUpCount != 1 || computed.Breadth.BrokenBoardCount != 1 || computed.Breadth.LimitDownCount != 1 || computed.Breadth.BrokenRatePct != 50.0 || computed.Breadth.TotalAmountYi != 11000 {
		t.Fatalf("自算情绪池指标错误: %+v", computed.Breadth)
	}

	// 6：验证统一数据底座健康度摘要。
	health := c.HealthSummary()
	if len(health) < 5 {
		t.Fatalf("健康度摘要缺失供应商: %+v", health)
	}
}

func TestFreeNewsCLSTelegraphAndYahooMacroFallback(t *testing.T) {
	c := NewClient()
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "cls.cn"):
				return jsonResponse(`{"data":{"roll_data":[{"title":"算力板块午后异动","content":"多只算力硬件股快速拉升","ctime":1767000000}]}}`), nil
			case strings.Contains(u, "yahoo.com"):
				return jsonResponse(`{"chart":{"result":[{"meta":{"regularMarketPrice":20000.0,"chartPreviousClose":19800.0,"regularMarketTime":1767000000}}]}}`), nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: http.NoBody}, nil
			}
		}),
	})
	defer restore()

	items, prov, err := c.FetchCLSTelegraph(t.Context(), 5)
	if err != nil || len(items) != 1 || prov.Source != "cls" || prov.Quality != QualityOK {
		t.Fatalf("财联社电报解析异常: items=%+v prov=%+v err=%v", items, prov, err)
	}
	macros, mProv, err := c.FetchYahooMacroFallback(t.Context())
	if err != nil || len(macros) != 5 || mProv.Source != "yahoo" || mProv.Quality != QualityOK || macros[0].PctChg != 1.01 {
		t.Fatalf("Yahoo 外围 5 指标解析异常: macros=%+v prov=%+v err=%v", macros, mProv, err)
	}
}

func TestApplyForwardAdjustDividendAndSplit(t *testing.T) {
	// 除权日 2026-06-10 发生 10 派 10 元 + 10 送 10 股：
	// 除权前一日收盘 21.00 元，前复权价应为 (21.00 - 1.00) / 2 = 10.00 元，与除权日开收盘 10.00 元无缝衔接（涨跌幅 0%）。
	rawBars := []DailyBar{
		{TradeDate: "2026-06-09", Open: 20.00, High: 22.00, Low: 19.80, Close: 21.00},
		{TradeDate: "2026-06-10", Open: 10.00, High: 10.50, Low: 9.90, Close: 10.00},
	}
	xdxrs := []TDXXDXR{
		{TradeDate: "2026-06-10", Category: 1, Fenhong: 10.0, Songzhuangu: 10.0},
	}
	adj := ApplyForwardAdjust(rawBars, xdxrs)
	if len(adj) != 2 || adj[0].Close != 10.0 || adj[1].Close != 10.0 || adj[1].PctChg != 0.0 {
		t.Fatalf("前复权计算异常: %+v", adj)
	}
}
