package main

import (
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/utils"
)

// maxQuestionRunes 允许用户粘贴完整盘面、复盘记录或持仓信息展开讨论。
const maxQuestionRunes = 4000

// maxRequestBytes 限制单次对话请求体体积（含多轮历史上下文）。
const maxRequestBytes = 256 << 10

type askRequest struct {
	ChatID       string                  `json:"chat_id"`       // 会话唯一标识（可选，用于自动持久化与续聊）
	MasterID     string                  `json:"master_id"`     // 指定本次对话所属的大师唯一标识（新会话生效，默认取平台默认大师）
	Title        string                  `json:"title"`         // 可选：新会话的规则标题（如从实战看板触发的“股票简称/代码-实战”）
	StockCode    string                  `json:"stock_code"`    // 可选：关联的 6 位 A 股代码（用于看板与会话双向跳转及复用）
	StockName    string                  `json:"stock_name"`    // 可选：关联的股票简称
	SourceScene  string                  `json:"source_scene"`  // 可选：来源场景（如 radar）
	Question     string                  `json:"question"`      // 本轮用户提问或粘贴的盘面描述
	Previous     string                  `json:"previous"`      // 上一轮命中的主题或卡片 ID
	HandoverNote string                  `json:"handover_note"` // 跨大师转问或看板带入的纯客观盘面/背景（可选）
	Mode         string                  `json:"mode"`          // 请求模式：chat / study / extract / search
	History      []knowledge.ChatMessage `json:"history"`       // 前端传入的历史消息兜底列表
}

// serverDeps 聚合 HTTP 服务所需的全部已装配依赖。
type serverDeps struct {
	Store         chatStore                 // 统一存储实现（知识检索、会话持久化、长期记忆、股票码表）
	Watchlist     market.WatchlistStore     // 用户自选股与持仓跟踪存储（可选）
	Portfolio     market.PortfolioStore     // 账户总资金与逐笔持仓交易流水存储（可选）
	RadarStore    knowledge.RadarStore      // 实战看板研判历史存储（可选）
	MarketClient  *market.Client            // 免费行情客户端与第三方耗时观测指标（可选）
	TSStore       *tsstore.Store            // DuckDB 分时与盘面快照时序库（可选）
	Pools         *pools.Service            // 三日票池复盘服务（可选）
	Radar         *radar.Service            // 多大师实战看板扫描与研判引擎（可选）
	RadarJobs     *radarjobs.Manager        // 看板后台任务管理器
	RadarNotifier *radarjobs.FeishuNotifier // 精选机会飞书通知
	Catalog       knowledge.Catalog         // 已核验的教学卡片与补充要点目录
	Masters       *knowledge.MasterRegistry // 多大师只读注册表（支持动态切换与按大师隔离）
	Mind          knowledge.Mind            // 默认大师第一人称身份画像与思想总纲
	Topics        []knowledge.Topic         // 默认大师跨来源专题知识目录
	Count         int                       // 已加载到知识库的总片段数
	Encoder       *retrieval.Encoder        // 本机 Jina 向量编码器
	Inference     retrieval.Inference       // 大模型推理配置（DeepSeek / Ollama）
	Tools         *agent.ToolRegistry       // 已注册的 Agent 原子工具表
	Skills        *agent.SkillRegistry      // 已注册的 Agent 领域技能表
	Runtime       *agent.Runtime            // 全局只读单例 Agent 运行时（多并发安全复用）
	ContextMgr    *agent.ContextManager     // 会话热窗口与滚动摘要压缩管理器
}

type masterSummary struct {
	ID      string `json:"id"`      // 大师唯一标识
	Name    string `json:"name"`    // 大师显示名称
	Tagline string `json:"tagline"` // 流派一句话定位
	Default bool   `json:"default"` // 是否为默认大师
	Count   int    `json:"count"`   // 归属该大师的可检索知识片段数
}

type catalogCategory struct {
	Category string        `json:"category"` // 知识地图分组名称
	Items    []catalogItem `json:"items"`    // 该分组下的专题条目列表
}

type catalogItem struct {
	ID      string `json:"id"`      // 专题唯一标识
	Name    string `json:"name"`    // 专题显示名称
	Summary string `json:"summary"` // 专题核心逻辑摘要
}

// newRouter 装配安全中间件、API 路由与嵌入式前端静态资源。
func newRouter(deps serverDeps) http.Handler {
	// 兼容测试构造场景：未显式传入多大师注册表、全局单例 Runtime 或 ContextMgr 时在此按只读依赖装配一次。
	if deps.Masters == nil {
		def := knowledge.DefaultMaster()
		if strings.TrimSpace(deps.Mind.Identity.Name) != "" {
			def.Mind = deps.Mind
			def.Name = deps.Mind.Identity.Name
		}
		def.Topics = deps.Topics
		def.Catalog = deps.Catalog
		def.PassageCount = deps.Count
		deps.Masters = knowledge.NewMasterRegistry(def)
	}
	if deps.Runtime == nil && deps.Tools != nil && deps.Skills != nil {
		deps.Runtime = agent.NewMultiMasterRuntime(deps.Masters, deps.Skills, deps.Tools, deps.Inference)
	}
	if deps.ContextMgr == nil {
		deps.ContextMgr = &agent.ContextManager{Store: deps.Store, Inference: deps.Inference}
	}

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), apiAccessLogger(), securityHeaders())

	historyRoutes(r, deps.Store)
	memoryRoutes(r, deps.Store)
	snapshotRoutes(r, deps.Store, deps.Catalog.Cards)
	radarRoutes(r, deps)
	poolRoutes(r, deps)
	traceRoutes(r, deps)
	r.GET("/favicon.ico", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	r.GET("/api/catalog", catalogHandler(deps))
	r.POST("/api/chat/stream", chatStreamHandler(deps))
	r.POST("/api/ask", askHandler(deps))

	mountFrontend(r)
	return r
}

// apiAccessLogger 为所有 /api/ 后端接口注入链路 req_id，并在每次请求处理完毕时打印 method、url、状态码与耗时日志。
func apiAccessLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.Next()
			return
		}
		started := time.Now()
		reqID := nextRequestID()
		c.Request = c.Request.WithContext(utils.WithRequestID(c.Request.Context(), reqID))

		c.Next()

		elapsedMS := fmt.Sprintf("%.2f", float64(time.Since(started).Microseconds())/1000.0)
		status := c.Writer.Status()
		rawURL := c.Request.URL.RequestURI()
		if rawURL == "" {
			rawURL = c.Request.URL.Path
		}
		attrs := []any{
			"req_id", reqID,
			"method", c.Request.Method,
			"url", rawURL,
			"status", status,
			"duration_ms", elapsedMS,
		}
		switch {
		case status >= http.StatusInternalServerError:
			slog.Error("接口请求", attrs...)
		case status >= http.StatusBadRequest:
			slog.Warn("接口请求", attrs...)
		default:
			slog.Info("接口请求", attrs...)
		}
	}
}

func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Header.Get("Sec-Fetch-Site") == "cross-site" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if origin := c.Request.Header.Get("Origin"); origin != "" && origin != "http://"+c.Request.Host {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		c.Next()
	}
}

func bindAskRequest(c *gin.Context) (askRequest, bool) {
	var req askRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxRequestBytes)
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil ||
		strings.TrimSpace(req.Question) == "" || utf8.RuneCountInString(req.Question) > maxQuestionRunes {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("请输入 1 到 %d 字的问题或盘面描述", maxQuestionRunes)})
		return askRequest{}, false
	}
	if req.Mode != "" && req.Mode != "chat" && req.Mode != "study" && req.Mode != "extract" && req.Mode != "search" {
		c.Status(http.StatusBadRequest)
		return askRequest{}, false
	}
	if req.ChatID != "" && !chatIDPattern.MatchString(req.ChatID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的会话标识"})
		return askRequest{}, false
	}
	if req.MasterID != "" && !chatIDPattern.MatchString(req.MasterID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的大师标识"})
		return askRequest{}, false
	}
	if req.StockCode != "" {
		req.StockCode = market.ExtractCode(req.StockCode)
	}
	if utf8.RuneCountInString(req.Title) > 60 {
		req.Title = string([]rune(req.Title)[:60])
	}
	if utf8.RuneCountInString(req.StockName) > 30 {
		req.StockName = string([]rune(req.StockName)[:30])
	}
	if req.SourceScene != "" && req.SourceScene != "radar" && req.SourceScene != "chat" {
		req.SourceScene = ""
	}
	if utf8.RuneCountInString(req.HandoverNote) > maxQuestionRunes {
		req.HandoverNote = string([]rune(req.HandoverNote)[:maxQuestionRunes])
	}
	if len(req.History) > 40 {
		req.History = req.History[len(req.History)-40:]
	}
	return req, true
}

func catalogHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		active := deps.Masters.Resolve(c.Query("master"))
		allMasters := deps.Masters.All()
		masterList := make([]masterSummary, 0, len(allMasters))
		for _, m := range allMasters {
			cnt := m.PassageCount
			if cnt == 0 && m.ID == deps.Masters.Default().ID {
				cnt = deps.Count
			}
			masterList = append(masterList, masterSummary{
				ID:      m.ID,
				Name:    m.Name,
				Tagline: m.Tagline,
				Default: m.Default,
				Count:   cnt,
			})
		}

		names := make([]string, 0, len(active.Topics)+len(active.Catalog.Cards))
		if len(active.Topics) > 0 {
			for _, topic := range active.Topics {
				names = append(names, topic.Name)
			}
		} else {
			for _, card := range active.Catalog.Cards {
				names = append(names, card.Name)
			}
		}
		activeCount := active.PassageCount
		if activeCount == 0 && active.ID == deps.Masters.Default().ID {
			activeCount = deps.Count
		}
		c.JSON(http.StatusOK, gin.H{
			"masters":       masterList,
			"active_master": active.ID,
			"master_name":   active.Name,
			"topics":        names,
			"categories":    groupTopics(active.Topics),
			"framework":     active.Mind.Framework,
			"count":         activeCount,
			"total_count":   deps.Count,
		})
	}
}

func chatStreamHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindAskRequest(c)
		if !ok {
			return
		}
		handleChatStream(c, deps, req)
	}
}

func askHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindAskRequest(c)
		if !ok {
			return
		}
		if req.Mode == "chat" || req.Mode == "study" {
			answer, err := handleChat(c, deps, req)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "知识库查询或校验失败"})
				return
			}
			c.JSON(http.StatusOK, answer)
			return
		}
		handleSearchOrExtract(c, deps, req)
	}
}

func handleSearchOrExtract(c *gin.Context, deps serverDeps, req askRequest) {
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
			var extractUsage retrieval.Usage
			inf := deps.Inference
			inf.Observe = func(u retrieval.Usage) {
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

func mountFrontend(r *gin.Engine) {
	static, err := fs.Sub(assets, "web/dist")
	if err != nil {
		panic(err)
	}
	index, err := fs.ReadFile(static, "index.html")
	if err != nil {
		panic(fmt.Errorf("读取首页: %w", err))
	}
	sub, err := fs.Sub(static, "assets")
	if err != nil {
		panic(err)
	}
	r.StaticFS("/assets", http.FS(sub))
	r.GET("/", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", index) })
	r.NoRoute(func(c *gin.Context) { c.JSON(http.StatusNotFound, gin.H{"error": "未找到资源"}) })
}

// groupTopics 保持专题定义顺序按分类聚合，供前端知识地图展示。
func groupTopics(topics []knowledge.Topic) []catalogCategory {
	var groups []catalogCategory
	indexByCat := map[string]int{}
	for _, topic := range topics {
		idx, ok := indexByCat[topic.Category]
		if !ok {
			idx = len(groups)
			indexByCat[topic.Category] = idx
			groups = append(groups, catalogCategory{Category: topic.Category})
		}
		groups[idx].Items = append(groups[idx].Items, catalogItem{
			ID:      topic.ID,
			Name:    topic.Name,
			Summary: topic.Summary,
		})
	}
	return groups
}
