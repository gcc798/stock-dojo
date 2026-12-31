package market

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type quoteTestStore struct {
	mu     sync.Mutex           // 保护内存报价读写
	quotes map[string]PoolStock // 按代码存放的测试报价
}

func (s *quoteTestStore) LoadQuotes(_ context.Context, codes []string) (map[string]PoolStock, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]PoolStock, len(codes))
	for _, code := range codes {
		if q, ok := s.quotes[code]; ok {
			out[code] = q
		}
	}
	return out, nil
}
func (s *quoteTestStore) SaveQuotes(_ context.Context, quotes map[string]PoolStock) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for code, quote := range quotes {
		s.quotes[code] = quote
	}
	return nil
}

type quoteTransport func(*http.Request) (*http.Response, error)

func (f quoteTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestQuoteOnlyUsesFuyaoAndReusesResult(t *testing.T) {
	c := NewClient()
	c.SetFuyaoAPIKey("test")
	c.SetQuoteStore(&quoteTestStore{quotes: make(map[string]PoolStock)})
	var calls atomic.Int32
	c.SetHTTPClientForTest(&http.Client{Transport: quoteTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.URL.Host != "fuyao.aicubes.cn" || req.URL.Query().Get("thscodes") != "600000.SH" {
			t.Errorf("报价查询访问了意外接口: %s", req.URL.Path)
		}
		body := fmt.Sprintf(`{"code":0,"data":{"timestamp":%d,"item":[{"ticker":"600000","last_price":10,"prev_price":9.8}]}}`, time.Now().Add(-time.Second).UnixMilli())
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	for range 2 {
		items, err := c.QueryQuotes(t.Context(), []string{"600000"}, false)
		if err != nil || items["600000"].Price != 10 || items["600000"].QuoteSource != "fuyao" {
			t.Fatalf("报价无效: %v %v", items, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("有效报价未复用，调用 %d 次", calls.Load())
	}
}

func TestStaleQuoteReadAndTargetedProviderFallback(t *testing.T) {
	c := NewClient()
	c.SetFuyaoAPIKey("test")
	c.SetQuoteStore(&quoteTestStore{quotes: map[string]PoolStock{
		"600000": {Code: "600000", Price: 8, SourceAt: ShanghaiNow().Add(-time.Hour)},
	}})
	var providers []string
	c.SetHTTPClientForTest(&http.Client{Transport: quoteTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "fuyao.aicubes.cn":
			providers = append(providers, "fuyao")
			if got := req.URL.Query().Get("thscodes"); got != "000521.SZ,600000.SH" {
				t.Errorf("扶摇查询标的错误: %q", got)
			}
			return jsonResponse(`{"code":0,"data":{"item":[{"ticker":"600000","last_price":10,"prev_price":9.8}]}}`), nil
		case "qt.gtimg.cn":
			providers = append(providers, "tencent")
			if req.URL.Path != "/q=sz000521" {
				t.Errorf("腾讯应只补查扶摇缺失的标的: %s", req.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: http.NoBody}, nil
		case "push2.eastmoney.com":
			providers = append(providers, "eastmoney")
			if got := req.URL.Query().Get("secids"); got != "0.000521" {
				t.Errorf("东财应只补查腾讯缺失的标的: %q", got)
			}
			return jsonResponse(`{"data":{"diff":[{"f2":4.42,"f12":"000521","f18":4.30}]}}`), nil
		default:
			return nil, fmt.Errorf("意外行情请求: %s", req.URL.Host)
		}
	})})

	codes := []string{"600000", "000521"}
	local, err := c.LatestQuotes(t.Context(), codes)
	if err != nil || len(providers) != 0 || local["600000"].Price != 8 {
		t.Fatalf("只读查询应返回本地结果且零外呼: quotes=%+v providers=%v err=%v", local, providers, err)
	}
	result, err := c.QueryQuotes(t.Context(), codes, false)
	if err != nil || !slices.Equal(providers, []string{"fuyao", "tencent", "eastmoney"}) {
		t.Fatalf("过期报价应回源并按优先级降级: providers=%v err=%v", providers, err)
	}
	if primary, fallback := result["600000"], result["000521"]; primary.QuoteSource != "fuyao" ||
		primary.Price != 10 || primary.PrevClose != 9.8 || fallback.QuoteSource != "eastmoney" || fallback.Price != 4.42 {
		t.Fatalf("主备源报价或价格口径错误: %+v", result)
	}
	local, err = c.LatestQuotes(t.Context(), codes)
	if err != nil || local["600000"].Price != 10 || local["000521"].Price != 4.42 || len(providers) != 3 {
		t.Fatalf("回源后应可直接读取已保存报价: quotes=%+v providers=%v err=%v", local, providers, err)
	}
}
