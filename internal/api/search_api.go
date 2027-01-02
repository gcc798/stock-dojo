package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
)

func handleSearchOrExtract(c *gin.Context, deps Deps, req askRequest) {
	ctx := c.Request.Context()
	reqID := requestIDFrom(ctx)
	started := time.Now()
	master := deps.Masters.Resolve(req.MasterID)
	slog.Info("原文检索开始", "req_id", reqID, "master", master.ID, "mode", req.Mode, "chat_id", req.ChatID, "question", previewText(req.Question, 48))
	cards := master.Catalog.Cards
	card := knowledge.Match(cards, req.Question, req.Previous)
	if knowledge.Boundary(req.Question) == "" && (req.Mode == "search" || req.Mode == "extract" || card == nil) {
		var rows []knowledge.Source
		var notice string
		var err error
		if req.Mode == "extract" && card != nil {
			var answer knowledge.Answer
			answer, err = knowledge.Ask(ctx, deps.Store, cards, req.Question, req.Previous)
			rows = answer.Sources
			notice = "单篇引文筛选"
		} else {
			rows, notice, err = retrieval.SearchDiverseForMaster(ctx, deps.Store, deps.Encoder, master.ID, req.Question)
		}
		if err != nil {
			slog.Error("原文检索失败", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "error", err)
			c.Status(http.StatusInternalServerError)
			return
		}
		if req.Mode == "extract" && len(rows) > 0 {
			extractStart := time.Now()
			var extractUsage llm.Usage
			inf := deps.Inference
			inf.Observe = func(u llm.Usage) {
				extractUsage.CacheHit += u.CacheHit
				extractUsage.CacheMiss += u.CacheMiss
				extractUsage.Output += u.Output
			}
			a, err := inf.Extract(ctx, req.Question, rows, card)
			if deps.TSStore != nil {
				status := "ok"
				errMsg := ""
				if err != nil {
					status = "error"
					errMsg = err.Error()
				}
				elapsed := time.Since(extractStart).Milliseconds()
				deps.TSStore.SaveLLMTraceAsync(tsstore.LLMTrace{
					TraceID:         fmt.Sprintf("ext-%d-%s", extractStart.UnixMilli(), reqID),
					ReqID:           reqID,
					Scene:           "extract",
					MasterID:        master.ID,
					ChatID:          req.ChatID,
					ChatTitle:       req.Title,
					StockCode:       req.StockCode,
					StockName:       req.StockName,
					SourceScene:     "extract",
					Provider:        inf.Provider,
					Model:           inf.Model,
					LLMStepCnt:      1,
					TotalMS:         elapsed,
					CacheHitTokens:  extractUsage.CacheHit,
					CacheMissTokens: extractUsage.CacheMiss,
					OutputTokens:    extractUsage.Output,
					Status:          status,
					ErrorMsg:        errMsg,
					InputPreview:    req.Question,
					OutputPreview:   a.Message,
					CreatedNS:       extractStart.UnixNano(),
				}, []tsstore.LLMObservation{
					{
						Seq:             1,
						Kind:            "llm",
						Name:            "原文要点摘录",
						Model:           inf.Model,
						StartedOffsetMS: 0,
						DurationMS:      elapsed,
						CacheHitTokens:  extractUsage.CacheHit,
						CacheMissTokens: extractUsage.CacheMiss,
						OutputTokens:    extractUsage.Output,
						FinishReason:    "stop",
						Status:          status,
						ErrorMsg:        errMsg,
						InputText:       req.Question,
						OutputText:      a.Message,
					},
				})
			}
			if err == nil {
				a.Message = notice + " · " + a.Message
				if card != nil && len(a.Points) > 0 {
					a.Topic = card.ID
					a.Sources = rows
					a.Message += " 下方附相关知识要点，便于核对其他条件。"
					a.Points = append(a.Points, card.DisplayPoints()...)
				}
				persistTurn(ctx, deps.Store, req.ChatID, master.ID, knowledge.ChatMeta{Title: req.Title, StockCode: req.StockCode, StockName: req.StockName, SourceScene: req.SourceScene}, req.Question, a)
				slog.Info("原文检索完成", "req_id", reqID, "mode", "摘录", "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "sources", len(a.Sources), "points", len(a.Points))
				c.JSON(http.StatusOK, a)
				return
			}
			slog.Warn("原文摘录降级", "req_id", reqID, "error", err)
			notice += " · 推理模型暂不可用，改为显示候选原文。"
		}
		if len(rows) == 0 {
			notice += " · 未找到相关知识依据。"
		} else {
			notice += " · 相关片段仅供核对。"
		}
		ans := knowledge.Answer{Title: "检索知识原文", Message: notice, Sources: rows}
		persistTurn(ctx, deps.Store, req.ChatID, master.ID, knowledge.ChatMeta{Title: req.Title, StockCode: req.StockCode, StockName: req.StockName, SourceScene: req.SourceScene}, req.Question, ans)
		slog.Info("原文检索完成", "req_id", reqID, "mode", "查原文", "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "sources", len(rows))
		c.JSON(http.StatusOK, ans)
		return
	}
	a, err := knowledge.Ask(ctx, deps.Store, cards, req.Question, req.Previous)
	if err != nil {
		slog.Error("原文检索失败", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "知识库查询或校验失败"})
		return
	}
	persistTurn(ctx, deps.Store, req.ChatID, master.ID, knowledge.ChatMeta{Title: req.Title, StockCode: req.StockCode, StockName: req.StockName, SourceScene: req.SourceScene}, req.Question, a)
	slog.Info("原文检索完成", "req_id", reqID, "mode", "专题卡片", "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "sources", len(a.Sources), "topic", a.Topic)
	c.JSON(http.StatusOK, a)
}
