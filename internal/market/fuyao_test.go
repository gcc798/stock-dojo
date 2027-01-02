package market

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type dailyBarRecordingStore struct {
	RegistryStore            // 用于满足市场查询契约的嵌入仓库
	saved         []DailyBar // 模拟持久化的日K列表
}

func (s *dailyBarRecordingStore) SaveDailyBars(_ context.Context, _ string, bars []DailyBar) error {
	s.saved = append(s.saved, bars...)
	return nil
}

func TestFuyaoDailyBarsKeepUnclosedBarOutOfStore(t *testing.T) {
	c := NewClient()
	c.SetFuyaoAPIKey("test")
	previous := time.Date(2026, 12, 28, 15, 0, 0, 0, ShanghaiNow().Location())
	current := previous.AddDate(0, 0, 1)
	c.SetHTTPClientForTest(&http.Client{Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query()
		if req.URL.Path != "/api/a-share/prices/historical-batch" ||
			query.Get("thscodes") != "600000.SH" || query.Get("interval") != "1d" || query.Get("adjust") != "forward" {
			t.Errorf("意外日 K 请求: %s", req.URL)
		}
		return jsonResponse(fmt.Sprintf(`{"code":0,"data":{"item":[{"thscode":"600000.SH","item":[{"date_ms":%d,"close_price":10,"volume":500},{"date_ms":%d,"close_price":11,"volume":300}]}]}}`,
			previous.UnixMilli(), current.UnixMilli())), nil
	})})
	store := &dailyBarRecordingStore{}
	bars := c.FetchDailyBarsBatchFuyao(t.Context(), []StockInfo{{Code: "600000"}}, store, current.Format(time.DateOnly), false)["600000"]
	if len(bars) != 2 || bars[1].PctChg != 10 || bars[1].Volume != 3 {
		t.Fatalf("当日日 K 应可用于分析，且保留涨幅与手数换算: %+v", bars)
	}
	if len(store.saved) != 1 || store.saved[0] != bars[0] {
		t.Fatalf("盘中只应保存已收盘日 K: %+v", store.saved)
	}
}

func TestFuyaoPrimaryIndicesTopicPoolsHotStocksAndCircuitBreaker(t *testing.T) {
	c := NewClient()
	c.SetFuyaoAPIKey("test-key-never-logged")
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			if req.Header.Get("X-api-key") != "test-key-never-logged" && strings.Contains(req.URL.Host, "fuyao.aicubes.cn") {
				t.Errorf("扶摇请求缺少 X-api-key 请求头: %s", req.URL.Path)
			}
			p := req.URL.Path
			switch {
			case p == "/api/a-share-index/prices/snapshot":
				return jsonResponse(`{"code":0,"message":"success","data":{"timestamp":1745046000000,"item":[{"thscode":"000001.SH","ticker":"1A0001","last_price":3562.5,"price_change_ratio_pct":0.25,"turnover":528200000000},{"thscode":"399001.SZ","ticker":"399001","last_price":10317.81,"price_change_ratio_pct":0.42,"turnover":636400000000}]}}`), nil
			case p == "/api/a-share/special-data/limit-up-statistics":
				return jsonResponse(`{"code":0,"message":"success","data":{"trade_date":"2026-04-20","seal_rate":0.82,"open_stock_count":14,"limit_up_stock_count":64,"exact_boards":[{"board_num":5,"stock_count":1},{"board_num":2,"stock_count":10}]}}`), nil
			case p == "/api/a-share/special-data/limit-up-pool":
				return jsonResponse(`{"code":0,"message":"success","data":{"pagination":{"total":64},"item":[{"ticker":"603986","name":"兆易创新","last_price":118.23,"price_change_ratio_pct":10.0,"limit_up_time":"09:34","open_times":1,"limit_up_reason":"存储芯片+国产替代","continue_day_cnt":3,"seal_money":180000000}]}}`), nil
			case p == "/api/a-share/special-data/limit-break-pool":
				return jsonResponse(`{"code":0,"message":"success","data":{"pagination":{"total":14},"item":[{"ticker":"300546","name":"雄帝科技","last_price":18.81,"price_change_ratio_pct":7.92,"open_times":2,"first_seal_time":"13:02","turnover_ratio_pct":22.1,"turnover":560000000}]}}`), nil
			case p == "/api/a-share/special-data/limit-down-pool":
				return jsonResponse(`{"code":0,"message":"success","data":{"pagination":{"total":5},"item":[]}}`), nil
			case p == "/api/a-share/special-data/hot-stock-list":
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"ticker":"300059","name":"东方财富"}]}}`), nil
			case p == "/api/a-share/special-data/skyrocket-list":
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"ticker":"002212","name":"天融信"}]}}`), nil
			case p == "/api/a-share/prices/snapshot":
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"ticker":"300059","last_price":22.5,"price_change_ratio_pct":3.1,"open_price":22.0,"high_price":22.8,"low_price":21.9,"prev_price":21.82,"turnover":3500000000},{"ticker":"002212","last_price":10.25,"price_change_ratio_pct":9.98,"open_price":9.25,"high_price":10.25,"low_price":9.25,"prev_price":9.32,"turnover":2280000000}]}}`), nil
			case p == "/api/a-share/prices/historical-batch":
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"thscode":"300059.SZ","item":[{"date_ms":1744905600000,"open_price":21.0,"high_price":22.0,"low_price":20.8,"close_price":21.82,"volume":12000000,"turnover":2600000000}]}]}}`), nil
			case p == "/api/a-share/special-data/dragon-tiger-list":
				return jsonResponse(`{"code":0,"message":"success","data":{"trade_date":"2026-12-29","stock_items":[{"ticker":"300059","net_value":150000000,"buy_value":420000000,"limit_reason":"券商放量异动","range_days":1}]}}`), nil
			case p == "/api/news/notice/list":
				return jsonResponse(`{"code":0,"message":"success","data":{"items":[{"title":"东方财富：年度业绩预告","date":"2026-12-29"}]}}`), nil
			case p == "/api/news/stock/timeline-list":
				return jsonResponse(`{"code":0,"message":"success","data":{"items":[{"title":"券商板块午后走强","publish_time_ms":1798540000000}]}}`), nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
			}
		}),
	})
	defer restore()

	indices, td, err := c.FetchIndicesWithDate(t.Context())
	if err != nil || len(indices) != 2 || td == "" {
		t.Fatalf("扶摇指数解析失败: indices=%+v td=%q err=%v", indices, td, err)
	}

	pools, err := c.FetchTopicPools(t.Context(), td, indices)
	if err != nil || pools.Breadth == nil || pools.Breadth.LimitUpCount != 64 || pools.Breadth.BrokenBoardCount != 14 || pools.Breadth.LimitDownCount != 5 || pools.Breadth.MaxConsecutive != 5 {
		t.Fatalf("扶摇涨停情绪池解析异常: pools=%+v err=%v", pools, err)
	}
	if len(pools.LimitUpStocks) != 1 || pools.LimitUpStocks[0].SectorName != "存储芯片" {
		t.Fatalf("扶摇涨停原因提取异常: %+v", pools.LimitUpStocks)
	}

	hot, err := c.FetchFuyaoHotStocks(t.Context(), 10)
	if err != nil || len(hot) != 2 {
		t.Fatalf("扶摇热股/飙升榜拉取异常: hot=%+v err=%v", hot, err)
	}

	barsMap := c.FetchDailyBarsBatchFuyao(t.Context(), []StockInfo{{Code: "300059", Market: "sz"}}, nil, "2026-04-20", true)
	if len(barsMap["300059"]) != 1 || barsMap["300059"][0].Close != 21.82 {
		t.Fatalf("扶摇批量历史日 K 解析异常: %+v", barsMap)
	}

	lhb, news := c.FetchAuxContext(t.Context(), StockInfo{Code: "300059", Market: "sz", Name: "东方财富"})
	if len(lhb) != 1 || lhb[0].NetBuyWan != 15000 || len(news) != 2 {
		t.Fatalf("扶摇龙虎榜或公告资讯解析异常: lhb=%+v news=%+v", lhb, news)
	}

	// 验证 daily_limited 429 自动熔断今日扶摇请求。
	restore429 := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"code":4001,"message":"daily_limited"}`)),
			}, nil
		}),
	})
	defer restore429()
	if _, err := c.fuyaoSearchStock(t.Context(), "茅台"); err == nil {
		t.Fatalf("期望 429 返回错误")
	}
	if c.HasFuyao() {
		t.Fatalf("触发 daily_limited 后应自动熔断当日扶摇调用")
	}
}

func TestDatedTopicPoolPaginationAndFallback(t *testing.T) {
	// date 测试使用的固定交易日
	const date = "2026-12-29"
	client := NewClient()
	client.SetFuyaoAPIKey("test-key")
	restore := client.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			params := req.URL.Query()
			switch req.URL.Path {
			case "/api/a-share/special-data/limit-up-pool":
				if params.Get("date_ms") != "1798473600000" {
					t.Errorf("扶摇历史日期应为上海零点: %s", params.Get("date_ms"))
				}
				if params.Get("page") == "1" {
					return jsonResponse(`{"code":0,"data":{"pagination":{"total":2},"item":[{"ticker":"000001","continue_day_cnt":1,"limit_up_reason":"题材甲+题材乙"}]}}`), nil
				}
				return jsonResponse(`{"code":0,"data":{"pagination":{"total":2},"item":[{"ticker":"000002","continue_day_cnt":2}]}}`), nil
			case "/api/a-share/special-data/limit-break-pool":
				return jsonResponse(`{"code":1002,"message":"参数不可用"}`), nil
			case "/getTopicZBPool":
				if params.Get("date") != "20261229" || params.Get("Pageindex") != "0" {
					t.Errorf("东财历史日期或页码不正确: %v", params)
				}
				return jsonResponse(`{"rc":0,"data":{"tc":1,"qdate":20261229,"pool":[{"c":"000003","m":0,"hs":12.5,"p":12760,"zbc":2,"hybk":"样本题材"}]}}`), nil
			case "/getTopicZTPool":
				return jsonResponse(`{"rc":0,"data":{"tc":1,"qdate":20261230,"pool":[{"c":"000004"}]}}`), nil
			default:
				t.Errorf("意外路径 %s", req.URL.Path)
				return jsonResponse(`{}`), nil
			}
		}),
	})
	defer restore()

	ztItems, err := client.FetchTopicPoolByDate(t.Context(), date, "zt")
	if err != nil {
		t.Fatal(err)
	}
	if len(ztItems) != 2 || ztItems[0].TopicReason != "题材甲+题材乙" {
		t.Fatalf("扶摇历史涨停池分页映射错误: %+v", ztItems)
	}
	if _, err := client.FetchTopicPoolByDate(t.Context(), date, "zb"); err == nil {
		t.Fatal("已配置扶摇时炸板池失败不应回退东财")
	}

	free := NewClient()
	free.SetHTTPClientForTest(client.httpClient)
	if _, err := free.FetchTopicPoolByDate(t.Context(), date, "zb"); err == nil {
		t.Fatal("纯免费去东财模式下，无收盘全市场快照时应诚实返回错误而非请求东财")
	}
}

func TestFuyaoConfiguredNeverCallsEastmoneyForSupportedData(t *testing.T) {
	c := NewClient()
	c.SetFuyaoAPIKey("test-key")
	restore := c.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "eastmoney.com") {
				t.Errorf("已配置扶摇时禁止访问东财接口: %s", req.URL)
				return nil, fmt.Errorf("禁止访问东财: %s", req.URL)
			}
			switch req.URL.Path {
			case "/api/a-share/prices/historical-batch":
				return jsonResponse(`{"code":0,"data":{"item":[{"thscode":"000795.SZ","item":[{"date_ms":1798646400000,"open_price":10,"high_price":10.5,"low_price":9.8,"close_price":10.2,"volume":10000,"turnover":10200000}]}]}}`), nil
			case "/api/news/notice/list", "/api/news/stock/timeline-list":
				return jsonResponse(`{"code":0,"data":{"items":[]}}`), nil
			default:
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
			}
		}),
	})
	defer restore()

	stock := StockInfo{Code: "000795", Market: "sz", Name: "英洛华"}
	bars, hit, err := c.FetchDailyBarsCached(t.Context(), stock, nil, "2027-01-02", true)
	if err != nil || hit || len(bars) != 1 || bars[0].Close != 10.2 {
		t.Fatalf("已配置扶摇时单股日 K 应通过扶摇获取: bars=%+v hit=%v err=%v", bars, hit, err)
	}
	if _, err := c.FetchTopicPools(t.Context(), "2027-01-02", nil); err == nil {
		t.Fatalf("扶摇专题池失败时应直接报错而不回退东财")
	}
	if _, err := c.SearchStock(t.Context(), "英洛华"); err == nil {
		t.Fatalf("扶摇标的搜索失败时应直接报错而不回退东财")
	}
	if dates := c.FetchPoolTradingDates(t.Context()); len(dates) != 0 {
		t.Fatalf("扶摇交易日历失败时应返回空而不回退东财: %+v", dates)
	}
	lhb, news := c.FetchAuxContext(t.Context(), stock)
	if len(lhb) != 0 || len(news) != 0 {
		t.Fatalf("扶摇龙虎榜失败或资讯为空时不应回退东财: lhb=%+v news=%+v", lhb, news)
	}
}

func TestFuyaoAnomaliesLadderAndMonitor(t *testing.T) {
	client := NewClient()
	client.SetFuyaoAPIKey("test-key")
	restore := client.SetHTTPClientForTest(&http.Client{
		Transport: mockRoundTripper(func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(req.URL.Path, "/anomaly-analysis-stock"):
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"thscode":"300059.SZ","tag_name":"大涨","analysis_content":"互联网金融+券商板块共振走强","keyword_list":["券商","金融科技"]}]}}`), nil
			case strings.Contains(req.URL.Path, "/limit-up-ladder"):
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"date":"20261229","boards":{"two_board":[{"thscode":"000001.SZ","ticker":"000001","name":"平安银行","board_num":2}],"three_board":[],"four_board":[{"thscode":"600519.SH","ticker":"600519","name":"贵州茅台","board_num":4}],"five_board":[],"six_board":[],"seven_over":[]}}]}}`), nil
			case strings.Contains(req.URL.Path, "/abnormal-monitor-list"):
				return jsonResponse(`{"code":0,"message":"success","data":{"item":[{"thscode":"600825.SH","name":"新华传媒","start_date_ms":1791734400000,"end_date_ms":null,"monitor_type":1,"monitor_label":"严重异动"}],"pagination":{"page":1,"size":30,"total":1,"has_next":false}}}`), nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
			}
		}),
	})
	defer restore()

	anoms, err := client.FetchFuyaoAnomalies(t.Context(), []string{"300059"})
	if err != nil || anoms["300059"].Content == "" {
		t.Fatalf("扶摇异动原因解析失败: err=%v map=%+v", err, anoms)
	}
	ladder, err := client.FetchFuyaoLimitUpLadder(t.Context())
	if err != nil || ladder == nil || ladder.MaxBoard != 4 || len(ladder.Tiers) != 2 {
		t.Fatalf("扶摇连板天梯解析失败: err=%v ladder=%+v", err, ladder)
	}
	monitors, err := client.FetchFuyaoAbnormalMonitors(t.Context())
	if err != nil || monitors["600825"].Label != "严重异动" {
		t.Fatalf("扶摇监管监控解析失败: err=%v monitors=%+v", err, monitors)
	}
}
