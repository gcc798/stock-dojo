package market

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"stock-dojo/internal/utils"
)

type mockRoundTripper func(req *http.Request) (*http.Response, error)

func (f mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestExtractCode(t *testing.T) {
	cases := []struct {
		text string // 该用例提供的原始输入文本
		want string // 该用例预期的结果
	}{
		{text: "帮我看看 300059 今天为什么冲高回落", want: "300059"},
		{text: "688256 寒武纪趋势走坏了吗？", want: "688256"},
		{text: "920001 北交所首日表现", want: "920001"},
		{text: "2026年12月29日竞价三一战法怎么用", want: ""},
		{text: "订单号 12345678 不应被误识别", want: ""},
	}
	for _, tc := range cases {
		if got := ExtractCode(tc.text); got != tc.want {
			t.Fatalf("ExtractCode(%q) = %q，期望 %q", tc.text, got, tc.want)
		}
	}
}

func TestExtractFeaturesAndBuildKnowledgeQuery(t *testing.T) {
	snap := &StockSnapshot{
		CapturedAt:   "2026-12-29 14:30",
		SessionState: "盘中实时",
		Stock:        StockInfo{Code: "300059", Market: "sz", Name: "东方财富", Industry: "证券"},
		Quote:        LiveQuote{Price: 18.2, OpenPct: 3.5, PctChg: 4.1, AmountYi: 85.2},
		Intraday:     &IntradaySummary{HitLimitUp: true, BrokenLimitUp: true, PullbackFromHighPct: 5.8, Summary: "冲高炸板回落"},
		Breadth:      &MarketBreadth{TradeDate: "2026-12-29", LimitUpCount: 51, BrokenBoardCount: 9, LimitDownCount: 16, BrokenRatePct: 15.0, MaxConsecutive: 4},
	}
	features := ExtractFeatures(snap)
	if len(features) < 3 {
		t.Fatalf("未能提炼足够的盘面特征：%v", features)
	}
	query := BuildKnowledgeQuery("东方财富今天为什么冲高回落？", snap)
	if !strings.Contains(query, "炸板六原则") || !strings.Contains(query, "证券") {
		t.Fatalf("知识库联动检索词未包含炸板或证券逻辑：%q", query)
	}
}

func TestScannerBatchQuotesSectorsAndIntradayVWAP(t *testing.T) {
	c := NewClient()
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "ulist.np/get"):
				return jsonResponse(`{"data":{"diff":[{"f2":25.5,"f3":5.2,"f6":1250000000,"f8":6.8,"f9":28.4,"f10":1.8,"f12":"300059","f13":0,"f14":"东方财富","f15":26.1,"f16":24.3,"f17":24.5,"f18":24.24,"f21":320000000000,"f62":150000000,"f100":"证券"}]}}`), nil
			case strings.Contains(u, "clist/get") && strings.Contains(u, "m:90+t:3"):
				return jsonResponse(`{"data":{"diff":[{"f12":"BK001","f14":"昨日涨停","f3":4.5,"f62":100000000,"f128":"干扰股","f140":"000001","f136":10.0},{"f12":"BK002","f14":"人形机器人","f3":3.8,"f62":3500000000,"f128":"中大力德","f140":"002896","f136":10.01}]}}`), nil
			case strings.Contains(u, "trends2/get"):
				return jsonResponse(`{"data":{"preClose":10.0,"trends":["2026-12-29 09:30,10.2,10.3,10.35,10.15,1000,1030000,10.25","2026-12-29 09:31,10.3,10.6,10.65,10.3,1500,1580000,10.40"]}}`), nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		}),
	})
	defer restore()

	ctx := utils.WithRequestID(t.Context(), "r-mkt")
	quotes, err := c.FetchBatchQuotes(ctx, []string{"300059"})
	if err != nil || len(quotes) != 1 || quotes["300059"].AmountYi != 12.5 || quotes["300059"].MainFlowWan != 15000 {
		t.Fatalf("批量报价解析异常: quotes=%+v err=%v", quotes, err)
	}

	sectors, err := c.FetchHotSectors(ctx, "concept", 5)
	if err != nil || len(sectors) != 1 || sectors[0].Name != "人形机器人" {
		t.Fatalf("热门板块过滤或解析异常: sectors=%+v err=%v", sectors, err)
	}

	summary, points, err := c.FetchIntradaySeries(ctx, StockInfo{Code: "002896", Market: "sz", Name: "中大力德"}, 10.0, 2.0)
	if err != nil || len(points) != 2 || summary.VWAP != 10.4 || summary.AboveVWAPPct <= 0 {
		t.Fatalf("分时序列与 VWAP 计算异常: summary=%+v points=%+v err=%v", summary, points, err)
	}

	metrics := c.Metrics().Snapshot()
	if len(metrics) < 3 {
		t.Fatalf("第三方接口耗时观测未记录全部接口: %+v", metrics)
	}
}

func TestTopicPoolsNumericFBTAndTencentGBKFallback(t *testing.T) {
	c := NewClient()
	// 构造含真实 GBK 字节的腾讯行情响应，确保备源不会产出 UTF-8 乱码。
	gbkLine := "v_sz000521=\"51~\xb3\xa4\xba\xe7\xc3\xc0\xc1\xe2~000521~4.42~4.30~4.32~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~20261229150000~0~2.79~4.50~4.25~0~0~19000~5.0~12.5~0~0~0~0~45.2~0~0~0~0~0.69\";"
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "sh000001"):
				return jsonResponse(`v_sh000001="1~index~000001~3562.50~3553.60~3555.00~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~20260420150000~0~0.25~3570~3540~0~0~52820000~0~0~0~0~0~0~0~0~0~0~0~1.0";`), nil
			case strings.Contains(u, "ulist.np/get"):
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			case strings.Contains(u, "qt.gtimg.cn/q=sz000521"):
				return jsonResponse(gbkLine), nil
			case strings.Contains(u, "getTopicZTPool"):
				return jsonResponse(`{"data":{"tc":62,"pool":[{"c":"002212","m":0,"n":"天融信","p":10250,"zdp":9.98,"amount":2280000000,"ltsz":11000000000,"turnoverratio":19.8,"fund":150000000,"fbt":93512,"lbc":2,"zbc":0,"hybk":"软件开发"}]}}`), nil
			case strings.Contains(u, "getTopicZBPool"):
				return jsonResponse(`{"data":{"tc":11,"pool":[{"c":"300546","m":0,"n":"雄帝科技","p":18810,"zdp":7.92,"amount":560000000,"ltsz":3000000000,"turnoverratio":22.1,"fund":"-","fbt":130210,"lbc":0,"zbc":2,"hybk":"计算机设备"}]}}`), nil
			case strings.Contains(u, "getTopicDTPool"):
				return jsonResponse(`{"data":{"tc":4}}`), nil
			case strings.Contains(u, "getTopicQSPool"):
				return jsonResponse(`{"data":{"pool":[]}}`), nil
			default:
				return jsonResponse(`{}`), nil
			}
		}),
	})
	defer restore()

	_, realDate, err := c.FetchIndicesWithDate(t.Context())
	if err != nil || realDate != "2026-04-20" {
		t.Fatalf("未正确从交易所行情提取真实交易日: date=%q err=%v", realDate, err)
	}

	quotes, err := c.FetchBatchQuotes(t.Context(), []string{"000521"})
	if err != nil || len(quotes) != 1 || quotes["000521"].Price != 4.42 || quotes["000521"].Name != "" {
		t.Fatalf("腾讯备源 GBK 名称未正确过滤防乱码: quotes=%+v err=%v", quotes, err)
	}

	pools, err := c.FetchTopicPools(t.Context(), realDate, nil)
	if err != nil || pools.Breadth == nil || pools.Breadth.LimitUpCount != 62 || pools.Breadth.BrokenBoardCount != 11 || pools.LimitUpStocks[0].FirstSealTime != "09:35:12" {
		t.Fatalf("涨停/炸板池数字型 fbt 解析异常: pools=%+v err=%v", pools, err)
	}
}

func TestTencentIntradayPrimaryVWAP(t *testing.T) {
	c := NewClient()
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "web.ifzq.gtimg.cn") {
				return jsonResponse(`{"code":0,"msg":"","data":{"sh603809":{"data":{"data":["0930 10.20 1000 1020000.00","0931 10.60 3000 3140000.00"]},"qt":{"sh603809":["1","name","603809","10.60","10.00"]}}}}`), nil
			}
			return &http.Response{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	})
	defer restore()

	sum, pts, err := c.FetchIntradaySeries(t.Context(), StockInfo{Code: "603809", Market: "sh", Name: "豪能股份"}, 0, 0)
	if err != nil || len(pts) != 2 {
		t.Fatalf("腾讯分时解析失败: sum=%+v pts=%+v err=%v", sum, pts, err)
	}
	// 累计成交额 3140000 / (3000*100) = 10.4666 -> round2 = 10.47，增量手数 3000-1000 = 2000。
	if pts[1].AvgPrice != 10.47 || pts[1].Volume != 2000 || sum.VWAP != 10.47 || sum.AboveVWAPPct <= 0 {
		t.Fatalf("腾讯分时 VWAP 或增量手数计算异常: sum=%+v pts=%+v", sum, pts)
	}
}

func TestIntradayForDateSkipsPreviousSessionInPrimaryAndCache(t *testing.T) {
	client := NewClient()
	restore := client.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Host {
			case "quotes.sina.cn":
				return jsonResponse(`var x=([{"day":"2026-12-30 15:00:00","open":"10","close":"10","volume":"100","amount":"1000"}]);`), nil
			case "web.ifzq.gtimg.cn":
				return jsonResponse(`{"code":0,"data":{"sz002439":{"data":{"date":"20261231","data":["0930 11.00 100 110000.00","0931 11.10 200 221000.00"]}}}}`), nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		}),
	})
	defer restore()
	stock := StockInfo{Code: "002439", Market: "sz"}
	yesterday, _, err := client.FetchIntradaySeries(t.Context(), stock, 10, 0)
	if err != nil || yesterday.TradeDate != "2026-12-30" {
		t.Fatalf("未正确提取新浪交易日: %+v %v", yesterday, err)
	}
	today, points, err := client.FetchIntradaySeriesForDate(t.Context(), stock, 10, 0, "2026-12-31")
	if err != nil || today.TradeDate != "2026-12-31" || len(points) != 2 || points[0].Minute != "09:30" {
		t.Fatalf("错误日期的缓存或行情源覆盖了当天分时: %+v %+v %v", today, points, err)
	}
	if _, _, err := client.FetchIntradaySeriesForDate(t.Context(), stock, 10, 0, "2027-01-04"); err == nil {
		t.Fatal("所有行情源缺少指定日期时应返回无可用分时")
	}
}
