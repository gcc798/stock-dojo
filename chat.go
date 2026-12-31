package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/utils"
)

// 对话执行预算与日志摘要截断常量。
const (
	chatTimeout          = 150 * time.Second // 单轮多步 Agent 工具调用与流式回答的端到端超时上限
	questionPreviewRunes = 50                // 终端日志中打印用户提问摘要的最大字符数
)

var reqSeq atomic.Uint64

func nextRequestID() string {
	return fmt.Sprintf("r-%04d", reqSeq.Add(1))
}

func requestIDFrom(ctx context.Context) string {
	if id := utils.RequestID(ctx); id != "" {
		return id
	}
	return nextRequestID()
}

func previewText(text string, limit int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(cleaned)
	if len(runes) <= limit {
		return cleaned
	}
	return string(runes[:limit]) + "…"
}

// chatStore 同时提供知识检索、会话持久化、用户长期记忆与本地股票静态码表存储能力。
type chatStore interface {
	knowledge.Repository
	knowledge.HistoryStore
	knowledge.MemoryStore
	market.RegistryStore
}

// loadSessionContext 从数据库加载会话并确定绑定大师，按“热窗口 + 滚动摘要”装配本轮上下文，同时读取跨大师共享的长期记忆。
func loadSessionContext(ctx context.Context, deps serverDeps, reqID string, req askRequest) (string, agent.SessionContext, []knowledge.MemoryItem) {
	var stored knowledge.Chat
	if req.ChatID != "" && deps.Store != nil {
		chat, err := deps.Store.GetChat(ctx, req.ChatID)
		if err != nil {
			if !errors.Is(err, knowledge.ErrMissing) {
				slog.Warn("读取会话历史失败", "req_id", reqID, "chat_id", req.ChatID, "error", err)
			}
		} else {
			stored = chat
		}
	}
	// 既有会话始终锁定其绑定的大师，防止同会话中途人格串台；新会话按请求指定的 master_id 解析。
	masterID := strings.TrimSpace(req.MasterID)
	if stored.MasterID != "" {
		masterID = stored.MasterID
	}
	if deps.Masters != nil {
		masterID = deps.Masters.Resolve(masterID).ID
	} else if masterID == "" {
		masterID = knowledge.DefaultMasterID
	}

	var session agent.SessionContext
	if deps.ContextMgr != nil {
		session = deps.ContextMgr.PrepareSession(ctx, reqID, stored, req.History, req.Previous)
	} else {
		session = agent.SessionContext{RecentHistory: req.History, PreviousTopic: req.Previous}
	}

	var memories []knowledge.MemoryItem
	if deps.Store != nil {
		list, err := deps.Store.ListMemories(ctx)
		if err != nil {
			slog.Warn("读取长期记忆失败", "req_id", reqID, "error", err)
		} else {
			memories = list
		}
	}
	return masterID, session, memories
}

// persistTurn 将已完成的单轮问答自动持久化到 SQLite 并绑定对应大师与可选关联标的，失败仅记日志不阻断用户阅读。
func persistTurn(ctx context.Context, db knowledge.HistoryStore, chatID, masterID string, meta knowledge.ChatMeta, question string, answer knowledge.Answer) (knowledge.Chat, bool) {
	if chatID == "" || db == nil {
		return knowledge.Chat{}, false
	}
	if meta.StockCode == "" {
		if snap, ok := answer.Market.(*market.StockSnapshot); ok && snap != nil && snap.Stock.Code != "" {
			meta.StockCode = snap.Stock.Code
			if meta.StockName == "" {
				meta.StockName = snap.Stock.Name
			}
		}
	}
	saved, err := db.AppendTurnWithMeta(ctx, chatID, masterID, meta, knowledge.Turn{Question: question, Answer: answer})
	if err != nil {
		slog.Warn("保存会话失败", "chat_id", chatID, "master", masterID, "error", err)
		return knowledge.Chat{}, false
	}
	return saved, true
}

// handleChat 是同步 JSON 对话入口，并发复用全局只读单例 Agent Runtime。
func handleChat(c *gin.Context, deps serverDeps, req askRequest) (knowledge.Answer, error) {
	started := time.Now()
	reqID := requestIDFrom(c.Request.Context())
	ctx, cancel := context.WithTimeout(utils.WithRequestID(c.Request.Context(), reqID), chatTimeout)
	defer cancel()

	masterID, session, memories := loadSessionContext(ctx, deps, reqID, req)
	portfolioCtx := buildLivePortfolioContext(ctx, deps, masterID)
	slog.Info("收到提问",
		"req_id", reqID,
		"mode", "sync",
		"master", masterID,
		"chat_id", req.ChatID,
		"history", len(session.RecentHistory),
		"summary", session.Summary != "",
		"memories", len(memories),
		"question", previewText(req.Question, questionPreviewRunes),
	)

	var usage retrieval.Usage
	calls := 0
	retrievalKind := "lexical"
	var firstTokenMS int64 = -1
	var onTrace func(tsstore.LLMTrace, []tsstore.LLMObservation)
	if deps.TSStore != nil {
		onTrace = deps.TSStore.SaveLLMTraceAsync
	}
	chatTitle := strings.TrimSpace(req.Title)
	if chatTitle == "" && deps.Store != nil && req.ChatID != "" {
		if existing, err := deps.Store.GetChat(ctx, req.ChatID); err == nil && strings.TrimSpace(existing.Title) != "" {
			chatTitle = strings.TrimSpace(existing.Title)
		}
	}
	answer, isFallback, err := deps.Runtime.Run(ctx, agent.Request{
		RequestID:        reqID,
		MasterID:         masterID,
		Question:         req.Question,
		Previous:         session.PreviousTopic,
		HandoverNote:     req.HandoverNote,
		PortfolioContext: portfolioCtx,
		SessionSummary:   session.Summary,
		UserMemories:     memories,
		History:          session.RecentHistory,
		ChatID:           req.ChatID,
		ChatTitle:        chatTitle,
		StockCode:        req.StockCode,
		StockName:        req.StockName,
		SourceScene:      req.SourceScene,
		OnTrace:          onTrace,
		Observe: func(u retrieval.Usage) {
			calls++
			usage.CacheHit += u.CacheHit
			usage.CacheMiss += u.CacheMiss
			usage.Output += u.Output
		},
	}, func(ev agent.Event) {
		if ev.Kind == agent.EventMeta && ev.Retrieval != "" {
			retrievalKind = ev.Retrieval
		}
		if ev.Kind == agent.EventDelta && firstTokenMS < 0 {
			firstTokenMS = time.Since(started).Milliseconds()
		}
	})
	if calls > 0 {
		setUsageHeaders(c, usage, calls)
	}
	if err != nil {
		slog.Error("对话失败", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "error", err)
		return knowledge.Answer{}, err
	}
	meta := knowledge.ChatMeta{
		Title:       req.Title,
		StockCode:   req.StockCode,
		StockName:   req.StockName,
		SourceScene: req.SourceScene,
	}
	_, persisted := persistTurn(ctx, deps.Store, req.ChatID, masterID, meta, req.Question, answer)
	slog.Info("回复完成",
		"req_id", reqID,
		"duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
		"ttft", formatMS(firstTokenMS),
		"retrieval", retrievalKind,
		"sources", len(answer.Sources),
		"market", answer.Market != nil,
		"fallback", isFallback,
		"persisted", persisted,
		"model_calls", calls,
		"cache_hit_tokens", usage.CacheHit,
		"cache_miss_tokens", usage.CacheMiss,
		"output_tokens", usage.Output,
	)
	c.Header("X-Chat-Retrieval", retrievalKind)
	c.Header("X-Chat-Evidence", evidenceIDs(answer.Sources))
	if isFallback {
		c.Header("X-Chat-Result", "fallback")
	} else {
		c.Header("X-Chat-Result", "generated")
	}
	return answer, nil
}

// handleChatStream 是 SSE 流式对话入口，并发复用全局只读单例 Agent Runtime 并将事件流转发为 SSE。
func handleChatStream(c *gin.Context, deps serverDeps, req askRequest) {
	started := time.Now()
	reqID := requestIDFrom(c.Request.Context())
	ctx, cancel := context.WithTimeout(utils.WithRequestID(c.Request.Context(), reqID), chatTimeout)
	defer cancel()

	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache, no-store")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	rc := http.NewResponseController(c.Writer)
	sendEvent := func(event string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		// 客户端主动断开时写入错误由外层 ctx.Err() 统一感知，此处无需逐帧重复记错。
		if _, writeErr := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, raw); writeErr == nil {
			_ = rc.Flush() // 底层连接断开时 Flush 失败无额外恢复动作
		}
	}

	masterID, session, memories := loadSessionContext(ctx, deps, reqID, req)
	portfolioCtx := buildLivePortfolioContext(ctx, deps, masterID)
	slog.Info("收到提问",
		"req_id", reqID,
		"mode", "stream",
		"master", masterID,
		"chat_id", req.ChatID,
		"history", len(session.RecentHistory),
		"summary", session.Summary != "",
		"memories", len(memories),
		"question", previewText(req.Question, questionPreviewRunes),
	)

	var usage retrieval.Usage
	calls := 0
	retrievalKind := "lexical"
	var firstTokenMS int64 = -1
	var onTrace func(tsstore.LLMTrace, []tsstore.LLMObservation)
	if deps.TSStore != nil {
		onTrace = deps.TSStore.SaveLLMTraceAsync
	}
	chatTitle := strings.TrimSpace(req.Title)
	if chatTitle == "" && deps.Store != nil && req.ChatID != "" {
		if existing, err := deps.Store.GetChat(ctx, req.ChatID); err == nil && strings.TrimSpace(existing.Title) != "" {
			chatTitle = strings.TrimSpace(existing.Title)
		}
	}
	answer, isFallback, err := deps.Runtime.Run(ctx, agent.Request{
		RequestID:        reqID,
		MasterID:         masterID,
		Question:         req.Question,
		Previous:         session.PreviousTopic,
		HandoverNote:     req.HandoverNote,
		PortfolioContext: portfolioCtx,
		SessionSummary:   session.Summary,
		UserMemories:     memories,
		History:          session.RecentHistory,
		ChatID:           req.ChatID,
		ChatTitle:        chatTitle,
		StockCode:        req.StockCode,
		StockName:        req.StockName,
		SourceScene:      req.SourceScene,
		OnTrace:          onTrace,
		Observe: func(u retrieval.Usage) {
			calls++
			usage.CacheHit += u.CacheHit
			usage.CacheMiss += u.CacheMiss
			usage.Output += u.Output
		},
	}, func(ev agent.Event) {
		switch ev.Kind {
		case agent.EventStatus:
			sendEvent("status", map[string]string{"stage": "thinking", "label": ev.Label})
		case agent.EventMeta:
			if ev.Retrieval != "" {
				retrievalKind = ev.Retrieval
			}
			sendEvent("meta", map[string]any{
				"retrieval": ev.Retrieval,
				"topics":    ev.Topics,
				"sources":   ev.Sources,
				"market":    ev.Market,
			})
		case agent.EventDelta:
			if firstTokenMS < 0 {
				firstTokenMS = time.Since(started).Milliseconds()
			}
			sendEvent("delta", map[string]string{"text": ev.Delta})
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			slog.Info("对话已取消", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()))
		} else {
			slog.Error("对话失败", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "error", err)
			sendEvent("error", map[string]string{"error": "回复传输中途中断，请重新发送或稍后再试。"})
		}
		return
	}

	meta := knowledge.ChatMeta{
		Title:       req.Title,
		StockCode:   req.StockCode,
		StockName:   req.StockName,
		SourceScene: req.SourceScene,
	}
	saved, persisted := persistTurn(ctx, deps.Store, req.ChatID, masterID, meta, req.Question, answer)
	slog.Info("回复完成",
		"req_id", reqID,
		"master", masterID,
		"duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
		"ttft", formatMS(firstTokenMS),
		"retrieval", retrievalKind,
		"sources", len(answer.Sources),
		"market", answer.Market != nil,
		"fallback", isFallback,
		"persisted", persisted,
		"model_calls", calls,
		"cache_hit_tokens", usage.CacheHit,
		"cache_miss_tokens", usage.CacheMiss,
		"output_tokens", usage.Output,
	)
	sendEvent("done", map[string]any{
		"answer":       answer,
		"fallback":     isFallback,
		"chat_id":      saved.ID,
		"master_id":    masterID,
		"title":        saved.Title,
		"stock_code":   saved.StockCode,
		"stock_name":   saved.StockName,
		"source_scene": saved.SourceScene,
		"persisted":    persisted,
	})
}

func formatMS(ms int64) string {
	if ms < 0 {
		return "-"
	}
	return fmt.Sprintf("%dms", ms)
}

func evidenceIDs(sources []knowledge.Source) string {
	ids := make([]string, 0, len(sources))
	for _, src := range sources {
		ids = append(ids, src.ID)
	}
	return strings.Join(ids, ",")
}

func setUsageHeaders(c *gin.Context, usage retrieval.Usage, calls int) {
	c.Header("X-Chat-Cache-Hit", fmt.Sprintf("%d", usage.CacheHit))
	c.Header("X-Chat-Cache-Miss", fmt.Sprintf("%d", usage.CacheMiss))
	c.Header("X-Chat-Output-Tokens", fmt.Sprintf("%d", usage.Output))
	c.Header("X-Chat-Billed-Calls", fmt.Sprintf("%d", calls))
}

// buildLivePortfolioContext 每轮对话前从本机 SQLite 实时组装紧凑且精确的账户、持仓(T+1/双成本/盈亏)与自选摘要，
// 优先复用当日最新看板现价（0ms），缺失时用腾讯极速批量报价补齐，确保任意新建或看板会话都自带准确持仓上下文。
func buildLivePortfolioContext(ctx context.Context, deps serverDeps, masterID string) string {
	if deps.Portfolio == nil && deps.Watchlist == nil {
		return ""
	}
	prof := market.DefaultAccountProfile()
	var trades []market.PositionTrade
	if deps.Portfolio != nil {
		if ap, err := deps.Portfolio.GetAccountProfile(ctx); err == nil {
			prof = ap
		}
		if trs, err := deps.Portfolio.ListPositionTrades(ctx, ""); err == nil {
			trades = trs
		}
	}
	var watch []market.WatchlistItem
	if deps.Watchlist != nil {
		if wl, err := deps.Watchlist.ListWatchlist(ctx); err == nil {
			watch = wl
		}
	}
	if prof.TotalCapital <= 0 && len(trades) == 0 && len(watch) == 0 {
		return ""
	}

	today := market.ShanghaiNow().Format("2006-01-02")
	type quickQuote struct {
		price     float64
		prevClose float64
		pctChg    float64
	}
	quoteByCode := map[string]quickQuote{}
	marketCycleNote := ""
	if deps.RadarStore != nil {
		if rec, err := deps.RadarStore.LatestRadarReport(ctx, masterID); err == nil && rec.ReportJSON != "" {
			var rep struct {
				TradeDate    string `json:"trade_date"`
				CapturedAt   string `json:"captured_at"`
				SessionState string `json:"session_state"`
				MarketView   *struct {
					CycleStage      string  `json:"cycle_stage"`
					Stance          string  `json:"stance"`
					SuggestedMaxPct float64 `json:"suggested_max_pct"`
				} `json:"market_view"`
				Watchlist []struct {
					Code      string  `json:"code"`
					Price     float64 `json:"price"`
					PrevClose float64 `json:"prev_close"`
					PctChg    float64 `json:"pct_chg"`
				} `json:"watchlist"`
			}
			if json.Unmarshal([]byte(rec.ReportJSON), &rep) == nil {
				if rep.MarketView != nil {
					marketCycleNote = fmt.Sprintf("最新看板(%s %s)：%s · %s · 建议仓位≤%.0f%%",
						rep.CapturedAt, rep.SessionState, rep.MarketView.CycleStage, rep.MarketView.Stance, rep.MarketView.SuggestedMaxPct)
				}
				if rep.TradeDate == today {
					for _, wc := range rep.Watchlist {
						if wc.Price > 0 {
							quoteByCode[wc.Code] = quickQuote{price: wc.Price, prevClose: wc.PrevClose, pctChg: wc.PctChg}
						}
					}
				}
			}
		}
	}

	tradesByCode := map[string][]market.PositionTrade{}
	nameByCode := map[string]string{}
	watchByCode := map[string]market.WatchlistItem{}
	var codes []string
	seen := map[string]bool{}
	addCode := func(code, name string) {
		if code == "" {
			return
		}
		if name != "" && nameByCode[code] == "" {
			nameByCode[code] = name
		}
		if !seen[code] {
			seen[code] = true
			codes = append(codes, code)
		}
	}
	for _, w := range watch {
		watchByCode[w.Code] = w
		addCode(w.Code, w.Name)
	}
	for _, tr := range trades {
		tradesByCode[tr.Code] = append(tradesByCode[tr.Code], tr)
		addCode(tr.Code, tr.Name)
	}

	// 若有标的缺少当日现价且行情客户端可用，用 1 次极速腾讯批量报价（~50ms，0 扶摇额度）补齐现价。
	var needCodes []string
	for _, code := range codes {
		if _, ok := quoteByCode[code]; !ok {
			needCodes = append(needCodes, code)
		}
	}
	if len(needCodes) > 0 && deps.MarketClient != nil {
		qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if qm, err := deps.MarketClient.FetchTencentBatchQuotesQuick(qCtx, needCodes); err == nil {
			for code, st := range qm {
				if st.Price > 0 {
					quoteByCode[code] = quickQuote{price: st.Price, prevClose: st.PrevClose, pctChg: st.PctChg}
				}
			}
		}
		cancel()
	}

	var (
		totalMV      float64
		totalToday   float64
		totalDiluted float64
		holdingLines []string
		watchLines   []string
	)
	for _, code := range codes {
		q := quoteByCode[code]
		prevClose := q.prevClose
		if prevClose <= 0 && q.price > 0 && q.pctChg != -100 {
			prevClose = q.price / (1 + q.pctChg/100)
		}
		w, hasW := watchByCode[code]
		name := nameByCode[code]
		if name == "" {
			name = code
		}
		sum := market.ComputePositionSummary(code, tradesByCode[code], today, q.price, prevClose, prof)
		if sum != nil {
			totalToday += sum.TodayPnL
			if sum.TotalShares > 0 {
				mv := sum.MarketValue
				if mv == 0 {
					mv = sum.CostAmount
				}
				totalMV += mv
				totalDiluted += sum.TotalPnL
				line := fmt.Sprintf("- %s(%s)：持仓%d手(今日可用%d手/锁%d手)，均价%.2f/含费摊薄%.3f",
					name, code, sum.TotalLots, sum.AvailableLots, sum.LockedLots, sum.AvgCost, sum.DilutedCost)
				if q.price > 0 {
					line += fmt.Sprintf("，现价%.2f(%+.2f%%)，持仓盈亏%+.2f元(%+.1f%%)，今日%+.2f元",
						q.price, q.pctChg, sum.TotalPnL, sum.TotalPnLPct, sum.TodayPnL)
				}
				if sum.PositionPct > 0 {
					line += fmt.Sprintf("，占总仓%.1f%%", sum.PositionPct)
				}
				if hasW && w.EntryNote != "" {
					line += "，备注:" + w.EntryNote
				}
				holdingLines = append(holdingLines, line)
				continue
			}
			if len(sum.TodayTrades) > 0 {
				totalDiluted += sum.TotalPnL
				watchLines = append(watchLines, fmt.Sprintf("- %s(%s)：今日已清仓（当前观察中，当日盈亏%+.2f元，累计含费%+.2f元）",
					name, code, sum.TodayPnL, sum.TotalPnL))
				continue
			}
		}
		if hasW {
			if w.Status == "holding" && w.CostPrice > 0 {
				holdingLines = append(holdingLines, fmt.Sprintf("- %s(%s)：已持仓（成本%.2f）", name, code, w.CostPrice))
			} else {
				line := fmt.Sprintf("- %s(%s)：自选观察中", name, code)
				if w.EntryNote != "" {
					line += "（备注:" + w.EntryNote + "）"
				}
				watchLines = append(watchLines, line)
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "【用户真实实盘账户与持仓/自选实时快照（%s，所有对话自动携带，勿反问持仓与成本）】\n", today)
	if prof.TotalCapital > 0 {
		fmt.Fprintf(&b, "账户总资产：%.2f元｜证券市值：%.0f元（总仓位%.1f%%）｜今日盈亏：%+.2f元｜持仓盈亏(含税费)：%+.2f元\n",
			prof.TotalCapital, totalMV, totalMV/prof.TotalCapital*100, totalToday, totalDiluted)
	} else if totalMV > 0 {
		fmt.Fprintf(&b, "证券市值：%.0f元｜今日盈亏：%+.2f元｜持仓盈亏(含税费)：%+.2f元\n", totalMV, totalToday, totalDiluted)
	}
	if marketCycleNote != "" {
		b.WriteString(marketCycleNote + "\n")
	}
	if len(holdingLines) > 0 {
		b.WriteString("当前持仓：\n")
		for _, l := range holdingLines {
			b.WriteString(l + "\n")
		}
	} else {
		b.WriteString("当前持仓：空仓\n")
	}
	if len(watchLines) > 0 {
		b.WriteString("自选观察 / 今日已清仓：\n")
		for _, l := range watchLines {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}
