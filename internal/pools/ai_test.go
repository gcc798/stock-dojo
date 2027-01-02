package pools

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
	"stock-dojo/internal/tsstore"
)

type poolTestTransport func(*http.Request) (*http.Response, error)

func (f poolTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPoolReviewValidatesAllBatchesBeforeSavingAdvice(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// date 测试使用的固定交易日
	const date = "2026-06-08"
	var codes []string
	var rolling []store.RollingPoolItem
	for index := range 7 {
		code := fmt.Sprintf("60000%d", index)
		codes = append(codes, code)
		rolling = append(rolling, store.RollingPoolItem{Code: code, Market: "sh", Name: code, FirstSeenDate: date, LastPoolDate: date, LastPoolTypes: "zt", HitCount: 1})
	}
	if err := db.UpsertRollingPoolItems(ctx, rolling); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateRollingPoolStatus(ctx, codes[0], store.PoolEliminated, "人工归档", "保留备注"); err != nil {
		t.Fatal(err)
	}

	var incomplete atomic.Bool
	incomplete.Store(true)
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: poolTestTransport(func(req *http.Request) (*http.Response, error) {
		var request struct {
			Messages []struct {
				Content string // 消息正文或业务内容
			} // 请求中发送的模型消息列表
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			return nil, err
		}
		var batch []struct {
			Code string // 对应的业务状态码或标的标识
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &batch); err != nil {
			return nil, err
		}
		items := make([]store.PoolAdvice, 0, len(batch))
		if !incomplete.Load() || len(batch) != 1 {
			for _, item := range batch {
				items = append(items, store.PoolAdvice{Code: item.Code, Status: "eliminate", Reason: "  量价走弱  "})
			}
		}
		content, err := json.Marshal(map[string]any{"items": items})
		if err != nil {
			return nil, err
		}
		body := fmt.Sprintf("{\"choices\":[{\"finish_reason\":\"stop\",\"message\":{\"content\":%q}}]}", string(content))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	defer restore()

	var traced []tsstore.LLMTrace
	svc := &Service{Store: db, Market: &mockMarket{}, AI: &Evaluator{
		Masters:   knowledge.NewMasterRegistry(knowledge.DefaultMaster()),
		Inference: retrieval.Inference{Provider: "deepseek", APIKey: "test"},
		OnTrace: func(trace tsstore.LLMTrace, _ []tsstore.LLMObservation) {
			traced = append(traced, trace)
		},
	}}
	if items, err := svc.EvaluateWithAI(ctx, "", codes); err == nil || err.Error() != "AI 形态复核返回名单不完整" || items != nil {
		t.Fatalf("批次返回不完整应拒绝整个复核: %+v %v", items, err)
	}
	if len(traced) != 1 || traced[0].Scene != "pool_ai" || traced[0].Status != "error" {
		t.Fatalf("失败复核也应记录 pool_ai 追踪: %+v", traced)
	}
	saved, err := db.ListRollingPoolItems(ctx, "")
	if err != nil || len(saved) != len(codes) {
		t.Fatalf("读取留存失败: %+v %v", saved, err)
	}
	for _, item := range saved {
		if item.AIStatus != "" || item.AIReason != "" {
			t.Fatalf("部分批次成功时不应写入建议: %+v", item)
		}
	}

	incomplete.Store(false)
	if items, err := svc.EvaluateWithAI(ctx, "", codes); err != nil || len(items) != len(codes) {
		t.Fatalf("完整批次应保存全部建议: %+v %v", items, err)
	}
	if len(traced) != 2 || traced[1].Scene != "pool_ai" || traced[1].Status != "ok" {
		t.Fatalf("成功复核应记录 pool_ai 追踪: %+v", traced)
	}
	saved, err = db.ListRollingPoolItems(ctx, "")
	if err != nil || len(saved) != len(codes) {
		t.Fatalf("读取已复核留存失败: %+v %v", saved, err)
	}
	for _, item := range saved {
		if item.AIStatus != "eliminate" || item.AIReason != "量价走弱" {
			t.Fatalf("建议未正确入库: %+v", item)
		}
		if item.Code == codes[0] {
			if item.Status != store.PoolEliminated || item.EliminateReason != "人工归档" || item.UserNote != "保留备注" {
				t.Fatalf("复核改写人工归档或备注: %+v", item)
			}
		} else if item.Status != store.PoolActive {
			t.Fatalf("模型建议不应改变观察状态: %+v", item)
		}
	}
}
