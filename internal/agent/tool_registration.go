package agent

import (
	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/retrieval"
)

// ToolDeps 汇总所有原子工具共享的基础设施依赖，便于在不同入口或测试中统一装配。
type ToolDeps struct {
	Pools        *pools.Service            // 三日票池只读工具
	External     *jin10.Service            // 财经事件及跨市场行情工具
	Repo         knowledge.Repository      // 本地知识库只读检索仓库
	Registry     market.RegistryStore      // 本地股票码表与历史日 K 缓存仓库
	Watchlist    market.WatchlistStore     // 用户自选与持仓观察列表存储（可选）
	Portfolio    portfolio.Store     // 用户账户总资金与逐笔交易流水存储（可选）
	RadarStore   knowledge.RadarStore      // 实战看板历史快照存储（可选）
	Memory       knowledge.MemoryStore     // 跨会话用户长期记忆存储（可选）
	Skills       *SkillRegistry            // 领域技能注册表，供 load_skill 按需加载正文（可选）
	Masters      *knowledge.MasterRegistry // 多大师只读注册表（支持按当前大师严格隔离知识与专题）
	Encoder      *retrieval.Encoder        // 本机语义向量编码器
	MarketClient *market.Client            // 免费公开 A 股行情客户端
	Catalog      knowledge.Catalog         // 兼容单大师测试的教学卡片与补充要点目录
	Mind         knowledge.Mind            // 兼容单大师测试的作者思想总纲
	Topics       []knowledge.Topic         // 兼容单大师测试的跨来源专题知识目录
}

// RegisterDefaultTools 向注册表装配全套标准原子工具；未传入行情、记忆或技能依赖时自动省略对应工具。
func RegisterDefaultTools(reg *ToolRegistry, deps ToolDeps) {
	if deps.Pools != nil {
		reg.Register(&poolReadTool{service: deps.Pools})
	}
	if deps.External != nil {
		reg.Register(&externalMarketTool{service: deps.External})
	}
	if deps.MarketClient != nil {
		reg.Register(&stockQuoteTool{client: deps.MarketClient})
	}
	reg.Register(&SearchKnowledgeTool{
		repo:    deps.Repo,
		encoder: deps.Encoder,
		masters: deps.Masters,
		catalog: deps.Catalog,
		topics:  deps.Topics,
	})
	reg.Register(&ListTopicsTool{
		masters: deps.Masters,
		mind:    deps.Mind,
		topics:  deps.Topics,
	})
	if deps.MarketClient != nil && deps.Registry != nil {
		reg.Register(&ResolveStockTool{
			store:  deps.Registry,
			client: deps.MarketClient,
		})
		reg.Register(&FetchStockSnapshotTool{
			store:  deps.Registry,
			client: deps.MarketClient,
		})
	}
	if deps.Portfolio != nil || deps.Watchlist != nil {
		reg.Register(&PortfolioTool{
			portfolio: deps.Portfolio,
			watchlist: deps.Watchlist,
			client:    deps.MarketClient,
		})
	}
	if deps.RadarStore != nil {
		reg.Register(&RadarSnapshotTool{
			store: deps.RadarStore,
		})
	}
	if deps.Memory != nil {
		reg.Register(&SaveUserMemoryTool{
			store: deps.Memory,
		})
	}
	if deps.Skills != nil {
		reg.Register(&LoadSkillTool{
			skills: deps.Skills,
		})
	}
}
