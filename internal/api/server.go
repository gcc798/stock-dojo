package api

import (
	"io/fs"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/market"
	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/portfolio"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
)

// Deps 聚合 HTTP 服务所需的全部已装配依赖。
type Deps struct {
	FrontendFS    fs.FS                     // 嵌入式前端静态资源（由 main 传入 web/dist，测试可留空）
	HTTPAccess    HTTPAccess                // 控制对外同源和身份认证的配置
	External      *jin10.Service            // 可选的金十外部行情与资讯服务
	Store         ChatStore                 // 统一存储实现（知识检索、会话持久化、长期记忆、股票码表）
	Watchlist     market.WatchlistStore     // 用户自选股与持仓跟踪存储（可选）
	Portfolio     portfolio.Store           // 账户总资金与逐笔持仓交易流水存储（可选）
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
	Inference     llm.Inference             // 大模型推理配置（DeepSeek / Ollama）
	Tools         *agent.ToolRegistry       // 已注册的 Agent 原子工具表
	Skills        *agent.SkillRegistry      // 已注册的 Agent 领域技能表
	Runtime       *agent.Runtime            // 全局只读单例 Agent 运行时（多并发安全复用）
	ContextMgr    *agent.ContextManager     // 会话热窗口与滚动摘要压缩管理器
}

// newRouter 装配安全中间件、API 路由与嵌入式前端静态资源。
func NewRouter(deps Deps) http.Handler {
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
	r.Use(gin.Recovery(), apiAccessLogger(), securityHeaders(deps.HTTPAccess.origin), deps.HTTPAccess.authorizeHTTP())

	historyRoutes(r, deps.Store)
	memoryRoutes(r, deps.Store)
	snapshotRoutes(r, deps.Store, deps.Catalog.Cards)
	radarRoutes(r, deps)
	watchlistRoutes(r, deps)
	portfolioRoutes(r, deps)
	marketMetricsRoutes(r, deps)
	outcomeRoutes(r, deps)
	poolRoutes(r, deps)
	traceRoutes(r, deps)
	r.GET("/favicon.ico", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	catalogRoutes(r, deps)
	chatRoutes(r, deps)

	mountFrontend(r, deps.FrontendFS)
	return r
}
