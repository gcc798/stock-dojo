package main

import (
	"context"
	"embed"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/utils"
)

//go:embed web/dist
var assets embed.FS

func main() {
	if err := run(); err != nil {
		slog.Error("服务运行失败", "error", err)
		os.Exit(1)
	}
}

// run 仅负责依赖装配、服务启动与信号优雅退出，不含具体业务逻辑。
func run() error {
	closeLogger, logDir := setupLogger()
	defer closeLogger()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1：加载推理配置、行情源配置与本地知识资产，并初始化数据库。
	inference, err := inferenceConfig(".env")
	if err != nil {
		return err
	}
	mktCfg, err := marketConfig(".env")
	if err != nil {
		return err
	}
	ka, err := loadKnowledgeAssets()
	if err != nil {
		return err
	}
	db, err := openDatabase(ctx, "data/knowledge.sqlite3", ka.Rows)
	if err != nil {
		return err
	}
	defer db.Close()

	tsDB, tsErr := tsstore.Open(ctx, "data/market_ts.duckdb")
	if tsErr != nil {
		slog.Warn("打开 DuckDB 时序分析库失败，看板分时落库已降级关闭", "error", tsErr)
	} else {
		defer tsDB.Close()
	}

	// 2：加载磁盘技能目录、装配本机向量编码器（内置种子模式下跳过 Python 编码器直接走 FTS5）、免费行情客户端、实战看板引擎与只读单例 Runtime。
	var encoder *retrieval.Encoder
	if ka.DataDir != "" && ka.DataDir != "built-in-seed" {
		encoder = &retrieval.Encoder{DataDir: ka.DataDir}
		defer encoder.Close()
	}
	marketClient := market.NewClient()
	if mktCfg.Provider != "free" && mktCfg.FuyaoAPIKey != "" {
		marketClient.SetFuyaoAPIKey(mktCfg.FuyaoAPIKey)
		slog.Info("已启用同花顺扶摇官方行情主源", "fallback", "eastmoney+tencent")
	}
	radarSvc := &radar.Service{
		Masters:       ka.Masters,
		MarketClient:  marketClient,
		Registry:      db,
		Watchlist:     db,
		ThreeDayPools: db,
		Portfolio:     db,
		RadarStore:    db,
		Repo:          db,
		Encoder:       encoder,
		TSStore:       tsDB,
		Inference:     inference,
		Profiles:      radar.NewProfileLoader("masters"),
	}
	getEnv, err := loadDotEnv(".env")
	if err != nil {
		return err
	}
	jobConfig, err := radarjobs.LoadConfig(getEnv("RADAR_JOBS_CONFIG", ""))
	if err != nil {
		return err
	}
	master := ka.Masters.Resolve(jobConfig.MasterID)
	if jobConfig.Enabled && jobConfig.MasterID != "" && master.ID != jobConfig.MasterID {
		return errors.New("RADAR_JOBS_CONFIG 中的大师不存在")
	}
	jobConfig.MasterID = master.ID
	marketClient.SetBreakerConfig(jobConfig.MarketBreaker)
	radarSvc.ModelBreaker = &utils.Breaker{Config: jobConfig.ModelBreaker}
	notifier, err := radarjobs.NewFeishu(jobConfig, db, getEnv("FEISHU_APP_ID", ""), getEnv("FEISHU_APP_SECRET", ""), getEnv("FEISHU_RADAR_OPEN_ID", ""))
	if err != nil {
		return err
	}
	if notifier != nil {
		radarSvc.SaveReviewedReport = notifier.SaveReview
	}
	jobs := radarjobs.New(ctx, radarSvc, jobConfig)
	defer jobs.Close()
	if notifier != nil {
		stopNotifier := notifier.Start(ctx)
		defer stopNotifier()
	}
	stopRadarSchedule := jobs.Start(jobConfig, marketClient)
	defer stopRadarSchedule()
	skills, err := agent.LoadSkillsDir("skills", true)
	if err != nil {
		return err
	}
	tools := agent.NewToolRegistry()
	agent.RegisterDefaultTools(tools, agent.ToolDeps{
		Repo:         db,
		Registry:     db,
		Watchlist:    db,
		Portfolio:    db,
		RadarStore:   db,
		Memory:       db,
		Skills:       skills,
		Masters:      ka.Masters,
		Encoder:      encoder,
		MarketClient: marketClient,
		Catalog:      ka.Catalog,
		Mind:         ka.Mind,
		Topics:       ka.Topics,
	})
	runtime := agent.NewMultiMasterRuntime(ka.Masters, skills, tools, inference)
	contextMgr := &agent.ContextManager{
		Store:     db,
		Inference: inference,
	}
	if tsDB != nil {
		contextMgr.OnTrace = tsDB.SaveLLMTraceAsync
	}

	// 3：装配 HTTP 路由并启动服务，收到退出信号后等待在途请求完成。
	server := http.Server{
		Addr: listenAddr(),
		Handler: newRouter(serverDeps{
			Store:         db,
			Watchlist:     db,
			Portfolio:     db,
			RadarStore:    db,
			MarketClient:  marketClient,
			TSStore:       tsDB,
			Radar:         radarSvc,
			RadarJobs:     jobs,
			RadarNotifier: notifier,
			Pools:         buildPoolService(db, marketClient, ka.Masters, encoder, inference),
			Catalog:       ka.Catalog,
			Masters:       ka.Masters,
			Mind:          ka.Mind,
			Topics:        ka.Topics,
			Count:         len(ka.Rows),
			Encoder:       encoder,
			Inference:     inference,
			Tools:         tools,
			Skills:        skills,
			Runtime:       runtime,
			ContextMgr:    contextMgr,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      180 * time.Second,
	}
	return serveGracefully(ctx, &server, ka, inference, tools, skills, logDir)
}

func serveGracefully(ctx context.Context, server *http.Server, ka knowledgeAssets, inference retrieval.Inference, tools *agent.ToolRegistry, skills *agent.SkillRegistry, logDir string) error {
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	slog.Info("服务已启动",
		"address", "http://"+server.Addr,
		"model", inference.Provider+"/"+inference.Model,
		"thinking", inference.Thinking,
		"masters", len(ka.Masters.All()),
		"knowledge", len(ka.Rows),
		"extra", ka.ExtraCount,
		"topics", len(ka.Topics),
		"skills", len(skills.All()),
		"tools", len(tools.Specs(nil)),
		"corpus", ka.DataDir,
		"log_dir", logDir,
	)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		slog.Info("服务正在关闭", "reason", "收到中断信号")
		timeout, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(timeout); err != nil {
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
