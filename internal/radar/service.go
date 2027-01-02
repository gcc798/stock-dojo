package radar

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/infra"
)

// 看板并发度、候选预筛规模与单阶段超时预算常量。
const (
	// wave1Workers 市场初步采集的最大并发数
	wave1Workers = 6
	// wave2Workers 个股行情补全的最大并发数
	wave2Workers = 8
	// maxHotSectorFetch 二次下钻板块的数量上限
	maxHotSectorFetch = 4
	// maxPreEnrichCount 进入个股补齐阶段的候选数量上限
	maxPreEnrichCount = 22
	// maxAuxFetchExternal 获取个股新闻等辅助证据的外部候选上限
	maxAuxFetchExternal = 10
	// wave1Timeout 市场级采集的最长时长
	wave1Timeout = 12 * time.Second
	// wave2Timeout 个股行情补齐的最长时长
	wave2Timeout = 15 * time.Second
	// aiJudgeTimeout 单次大师结构化研判的最长时间
	aiJudgeTimeout = 75 * time.Second
	// aiJudgeTokenBudget 大师研判的输出Token预算
	aiJudgeTokenBudget = 3500
	// disclaimerText 看板呈现的操作边界说明
	disclaimerText = "以上看板基于公开实时行情与大师思想模型做客观筛选与实战推演，仅供学习与个人复盘参考，不构成任何投资建议，买卖操作请自主决策。"
)

// Service 编排全市场并行扫描、动态按大师配置的多维初筛、DuckDB 时序落库与大师结构化研判。
type Service struct {
	External           *jin10.Service                                                    // 金十只读证据提供者
	SaveReviewedReport func(context.Context, knowledge.RadarReportRecord, *Report) error // 原子保存研判报告及待发通知

	ModelBreaker  *infra.Breaker            // 看板大师重评独立熔断器
	Masters       *knowledge.MasterRegistry // 多大师只读注册表
	MarketClient  *market.Client            // 带协程池与耗时观测的免费行情客户端
	Registry      market.RegistryStore      // 本地股票静态码表与已收盘日 K 缓存
	ThreeDayPools ThreeDayPoolReader        // 三日留存资料和交易日只读来源（可选）
	Watchlist     market.WatchlistStore     // 用户自选股与持仓状态持久化仓库
	Portfolio     portfolio.Store     // 账户总资金与逐笔持仓交易流水持久化仓库（可选）
	RadarStore    knowledge.RadarStore      // 看板研判历史持久化（SQLite）
	Repo          knowledge.Repository      // 大师知识库只读检索仓库
	Encoder       *retrieval.Encoder        // 本机语义向量编码器（可选）
	TSStore       *tsstore.Store            // DuckDB 分时与刷新轨迹时序库（可选）
	Inference     llm.Inference       // 大模型推理配置
	Profiles      *ProfileLoader            // masters/<id>/radar.json 热加载器
	knowMu        sync.Mutex                // 保护大师核心战法检索缓存的并发读写
	knowCache     map[string][]string       // 键为 masterID|queries，避免重复并发撞单进程向量编码器
	aiMu          sync.Mutex                // 保护同交易日最近一次大师重评结论缓存，供高频快刷继承剧本
	aiCache       map[string]cachedAIEval   // 键为 masterID|tradeDate
	now           func() time.Time          // 测试中固定上海时点，线上默认使用当前时间
}

func (s *Service) shanghaiNow() time.Time {
	if s.now != nil {
		return s.now()
	}
	return market.ShanghaiNow()
}

// ProfileSummary 返回指定大师当前生效的选股配置摘要，供前端展示维度侧重。
func (s *Service) ProfileSummary(masterID string) Profile {
	if s.Profiles == nil {
		return DefaultProfile()
	}
	return s.Profiles.Load(masterID)
}

// Refresh 执行两阶段实战看板刷新：阶段 1 通过协程池极速输出 0 Token 客观看板并写入 DuckDB；阶段 2（mode=ai）联动知识库生成大师研判。
func (s *Service) Refresh(ctx context.Context, req RefreshRequest, onEvent func(StreamEvent)) (*Report, error) {
	totalStart := time.Now()
	if req.RequestID != "" {
		ctx = infra.WithRequestID(ctx, req.RequestID)
	}
	mode := "fast"
	if strings.EqualFold(strings.TrimSpace(req.Mode), "ai") {
		mode = "ai"
	}
	master := s.Masters.Resolve(req.MasterID)
	profile := s.ProfileSummary(master.ID)

	emit := func(ev StreamEvent) {
		if onEvent != nil {
			onEvent(ev)
		}
	}
	collection, err := s.collectObjective(ctx, req, master, profile, mode, emit)
	if err != nil {
		return nil, err
	}
	report := collection.report
	report.Timing.DuckDBMS, report.Timing.IntradayPoints = s.recordObjectiveRun(ctx, report, collection.intraday, req.RequestID, totalStart)
	report.Timing.TotalMS = time.Since(totalStart).Milliseconds()

	report.APIMetrics = s.MarketClient.Metrics().Snapshot()

	emit(StreamEvent{Kind: "objective", Stage: "objective", Label: "客观盘面与多维打分已就绪", Report: report})

	// 6：按请求研判并发布报告。客观采集和大师重评都使用同一版本。
	if mode == "ai" {
		s.reviewReport(ctx, master, profile, report, collection.accountProfile, emit)
	}
	if err := s.persistReport(ctx, report); err != nil {
		return nil, err
	}

	slog.Info("看板刷新完成",
		"req_id", req.RequestID,
		"master", master.ID,
		"mode", mode,
		"seeds", report.Timing.SeedCount,
		"candidates", report.Timing.CandidateCount,
		"watchlist", report.Timing.WatchlistCount,
		"wave1_ms", report.Timing.Wave1MS,
		"filter_ms", report.Timing.FilterMS,
		"wave2_ms", report.Timing.Wave2MS,
		"duckdb_ms", report.Timing.DuckDBMS,
		"ai_ms", report.Timing.AIMS,
		"total_ms", report.Timing.TotalMS,
		"daily_cache_hits", report.Timing.DailyCacheHits,
		"intraday_points", report.Timing.IntradayPoints,
	)

	emit(StreamEvent{Kind: "done", Stage: "done", Label: "刷新完成", Report: report})
	return report, nil
}
