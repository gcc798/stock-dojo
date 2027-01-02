package radar

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/infra"
)

func (s *Service) runMasterEvaluation(ctx context.Context, master knowledge.Master, profile Profile, report *Report) {
	// 1：按“大师 + 固定战法词”串行检索并缓存知识库要点，避免并发撞单进程 Jina 编码器触发“编码器忙”降级。
	aiTraceStart := time.Now()
	knowStart := time.Now()
	knowCacheHit := false
	var knowledgeSnippets []string
	if s.Repo != nil && len(profile.KnowledgeQueries) > 0 {
		cacheKey := master.ID + "|" + strings.Join(profile.KnowledgeQueries, "||")
		s.knowMu.Lock()
		cached, hit := s.knowCache[cacheKey]
		s.knowMu.Unlock()
		if hit {
			knowCacheHit = true
			knowledgeSnippets = slices.Clone(cached)
		} else {
			res, _ := infra.RunBatch(
				ctx,
				infra.BatchOptions{Name: "radar_knowledge_retrieval", Workers: 1},
				profile.KnowledgeQueries,
				func(q string, _ int) string { return q },
				func(taskCtx context.Context, q string) (string, error) {
					rows, _, err := retrieval.SearchDiverseForMaster(taskCtx, s.Repo, s.Encoder, master.ID, q)
					if err != nil {
						return "", err
					}
					var b strings.Builder
					for _, r := range rows[:min(2, len(rows))] {
						text := strings.TrimSpace(r.Clean)
						if text == "" {
							text = strings.TrimSpace(r.Text)
						}
						runes := []rune(text)
						if len(runes) > 220 {
							text = string(runes[:220]) + "…"
						}
						fmt.Fprintf(&b, "- [%s] %s\n", r.Title, text)
					}
					return b.String(), nil
				},
			)
			for _, r := range res {
				if r.Err == nil && strings.TrimSpace(r.Value) != "" {
					knowledgeSnippets = append(knowledgeSnippets, r.Value)
				}
			}
			if len(knowledgeSnippets) > 0 {
				s.knowMu.Lock()
				if s.knowCache == nil {
					s.knowCache = map[string][]string{}
				}
				s.knowCache[cacheKey] = slices.Clone(knowledgeSnippets)
				s.knowMu.Unlock()
			}
		}
	}

	knowElapsed := time.Since(knowStart).Milliseconds()
	// 2：无云端或本地推理可用时直接优雅降级为规则研判。
	if s.Inference.Provider == "deepseek" && strings.TrimSpace(s.Inference.APIKey) == "" {
		applyFallbackEvaluation(master, report)
		return
	}

	finish, err := s.ModelBreaker.Begin(time.Now())
	if err != nil {
		applyFallbackEvaluation(master, report)
		return
	}

	systemPrompt, userPrompt := buildRadarPrompts(master, profile, report, knowledgeSnippets)
	var llmResp struct {
		MarketView struct {
			CycleStage      string   `json:"cycle_stage"`       // 研判识别的情绪或周期阶段
			Stance          string   `json:"stance"`            // 大师本轮的市场立场
			SuggestedMaxPct float64  `json:"suggested_max_pct"` // 研判建议的账户持仓上限百分比
			ActionBoundary  string   `json:"action_boundary"`   // 大师给出的行动边界
			Summary         string   `json:"summary"`           // 报告或推理结果的摘要
			MainlineNote    string   `json:"mainline_note"`     // 研判对当前主线题材的说明
			NoBuyMode       bool     `json:"no_buy_mode"`       // 本轮是否触发停止新增精选的约束
			NoBuyReason     string   `json:"no_buy_reason"`     // 触发停止新增精选的原因
			AvoidWarnings   []string `json:"avoid_warnings"`    // 研判中需要规避的风险提示
		} `json:"market_view"` // 大师对市场环境的结构化判断
		Stocks []struct {
			Code          string `json:"code"`           // 对应的业务状态码或标的标识
			Verdict       string `json:"verdict"`        // 按约定枚举返回的个股研判
			StrategyTag   string `json:"strategy_tag"`   // 大师为该标的标记的策略类别
			Thesis        string `json:"thesis"`         // 个股研判的主要依据
			ConfirmSignal string `json:"confirm_signal"` // 确认剧本所需的盘口或价格信号
			TrimSignal    string `json:"trim_signal"`    // 触发减仓观察的价格或盘口条件
			InvalidSignal string `json:"invalid_signal"` // 触发剧本失效的观察条件
			RiskNote      string `json:"risk_note"`      // 个股研判中的风险说明
		} `json:"stocks"` // 按标的返回的行情或个股研判列表
	}

	started := time.Now()
	rawJSON, llmUsage, retried, err := s.Inference.CompleteJSONDetailed(ctx, systemPrompt, userPrompt, aiJudgeTokenBudget, false, &llmResp)
	modelErr := err
	if modelErr == nil && strings.TrimSpace(llmResp.MarketView.Summary) == "" {
		modelErr = errors.New("模型返回摘要为空")
	}
	finish(infra.ClassifyDependencyFailure(modelErr))

	llmElapsed := time.Since(started).Milliseconds()
	s.MarketClient.Metrics().Observe(ctx, infra.CallObservation{
		Provider:      s.Inference.Provider,
		Endpoint:      "radar_judge",
		Target:        master.ID,
		Duration:      time.Since(started),
		Err:           err,
		SlowThreshold: 12 * time.Second,
	})

	recordRadarTrace := func(status, errMsg, title string) {
		if s.TSStore == nil {
			return
		}
		model := s.Inference.Model
		if model == "" && s.Inference.Provider != "deepseek" {
			model = llm.DefaultLocalModel
		}
		steps := 1
		if retried {
			steps = 2
		}
		knowNote := fmt.Sprintf("查询词：%s\n缓存命中：%v\n\n%s", strings.Join(profile.KnowledgeQueries, " | "), knowCacheHit, strings.Join(knowledgeSnippets, "\n"))
		limitUpCnt := 0
		if report.Breadth != nil {
			limitUpCnt = report.Breadth.LimitUpCount
		}
		traceID := fmt.Sprintf("rdr-%d-%s", aiTraceStart.UnixMilli(), infra.RequestID(ctx))
		s.TSStore.SaveLLMTraceAsync(tsstore.LLMTrace{
			TraceID:         traceID,
			ReqID:           infra.RequestID(ctx),
			Scene:           "radar_ai",
			MasterID:        master.ID,
			ChatTitle:       title,
			SourceScene:     "radar_refresh",
			Provider:        s.Inference.Provider,
			Model:           model,
			Thinking:        false,
			LLMStepCnt:      steps,
			TotalMS:         time.Since(aiTraceStart).Milliseconds(),
			CacheHitTokens:  llmUsage.CacheHit,
			CacheMissTokens: llmUsage.CacheMiss,
			OutputTokens:    llmUsage.Output,
			TotalTokens:     llmUsage.CacheHit + llmUsage.CacheMiss + llmUsage.Output,
			Status:          status,
			ErrorMsg:        errMsg,
			InputPreview:    fmt.Sprintf("持仓/观察 %d 只 · 候选 %d 只 · 涨停 %d 家", len(report.Watchlist), len(report.Candidates), limitUpCnt),
			OutputPreview:   strings.TrimSpace(llmResp.MarketView.Summary),
			CreatedNS:       aiTraceStart.UnixNano(),
		}, []tsstore.LLMObservation{
			{
				Seq:             1,
				Kind:            "knowledge",
				Name:            "战法知识库预检",
				StartedOffsetMS: 0,
				DurationMS:      knowElapsed,
				Status:          "ok",
				InputText:       strings.Join(profile.KnowledgeQueries, "\n"),
				OutputText:      knowNote,
			},
			{
				Seq:             2,
				Kind:            "llm",
				Name:            "大师重评 JSON 推理",
				Model:           model,
				Thinking:        false,
				StartedOffsetMS: started.Sub(aiTraceStart).Milliseconds(),
				DurationMS:      llmElapsed,
				CacheHitTokens:  llmUsage.CacheHit,
				CacheMissTokens: llmUsage.CacheMiss,
				OutputTokens:    llmUsage.Output,
				FinishReason:    "stop",
				Status:          status,
				ErrorMsg:        errMsg,
				InputText:       "【System Prompt】\n" + systemPrompt + "\n\n【User Prompt】\n" + userPrompt,
				OutputText:      rawJSON,
			},
		})
	}

	if err != nil || strings.TrimSpace(llmResp.MarketView.Summary) == "" {
		slog.Warn("大师看板大模型研判失败，已降级为离线规则推演", "req_id", infra.RequestID(ctx), "master", master.ID, "error", err)
		errText := "模型返回摘要为空"
		if err != nil {
			errText = err.Error()
		}
		recordRadarTrace("fallback", errText, fmt.Sprintf("%s · 大师重评降级", master.Name))
		applyFallbackEvaluation(master, report)
		return
	}
	recordRadarTrace("ok", "", fmt.Sprintf("%s · %s", strings.TrimSpace(llmResp.MarketView.CycleStage), strings.TrimSpace(llmResp.MarketView.Stance)))

	stage := strings.TrimSpace(llmResp.MarketView.CycleStage)
	defMaxPct, defBoundary := SuggestedMaxPositionByCycle(stage)
	maxPct := llmResp.MarketView.SuggestedMaxPct
	if maxPct <= 0 || maxPct > 90 {
		maxPct = defMaxPct
	}
	boundary := strings.TrimSpace(llmResp.MarketView.ActionBoundary)
	if boundary == "" {
		boundary = defBoundary
	}

	report.MarketView = &MasterMarketView{
		CycleStage:      stage,
		Stance:          strings.TrimSpace(llmResp.MarketView.Stance),
		SuggestedMaxPct: round2(maxPct),
		ActionBoundary:  boundary,
		Summary:         strings.TrimSpace(llmResp.MarketView.Summary),
		MainlineNote:    strings.TrimSpace(llmResp.MarketView.MainlineNote),
		NoBuyMode:       llmResp.MarketView.NoBuyMode,
		NoBuyReason:     strings.TrimSpace(llmResp.MarketView.NoBuyReason),
		AvoidWarnings:   llmResp.MarketView.AvoidWarnings,
		Fallback:        false,
	}

	verdictMap := map[string]*MasterVerdict{}
	for _, st := range llmResp.Stocks {
		code := market.ExtractCode(st.Code)
		if code == "" {
			continue
		}
		v := normalizeVerdict(st.Verdict)
		verdictMap[code] = &MasterVerdict{
			Verdict:       v,
			VerdictLabel:  verdictLabel(v),
			StrategyTag:   strings.TrimSpace(st.StrategyTag),
			Thesis:        strings.TrimSpace(st.Thesis),
			ConfirmSignal: strings.TrimSpace(st.ConfirmSignal),
			TrimSignal:    strings.TrimSpace(st.TrimSignal),
			InvalidSignal: strings.TrimSpace(st.InvalidSignal),
			RiskNote:      strings.TrimSpace(st.RiskNote),
		}
	}

	for i := range report.Watchlist {
		if v, ok := verdictMap[report.Watchlist[i].Code]; ok {
			report.Watchlist[i].Verdict = v
		} else {
			report.Watchlist[i].Verdict = buildFallbackStockVerdict(report.Watchlist[i])
		}
	}
	for i := range report.Candidates {
		if v, ok := verdictMap[report.Candidates[i].Code]; ok {
			report.Candidates[i].Verdict = v
		} else {
			report.Candidates[i].Verdict = buildFallbackStockVerdict(report.Candidates[i])
		}
	}
}

func normalizeVerdict(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "focus", "重点观察":
		return "focus"
	case "hold", "持有观察":
		return "hold"
	case "reduce", "警惕减仓":
		return "reduce"
	case "avoid", "回避", "破位防守":
		return "avoid"
	default:
		return "watch"
	}
}

func verdictLabel(v string) string {
	switch v {
	case "focus":
		return "重点观察"
	case "hold":
		return "持有观察"
	case "reduce":
		return "警惕减仓"
	case "avoid":
		return "谨慎回避"
	default:
		return "待确认"
	}
}
