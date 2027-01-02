package main

import (
	"context"
	"embed"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/api"
	"stock-dojo/internal/infra"
	"stock-dojo/internal/market"
	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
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

	// 1：校验配置、知识和技能，再打开持久化资源。
	cfg, err := loadStartupConfig(".env")
	if err != nil {
		return err
	}
	inference, mktCfg, jobConfig := cfg.inference, cfg.market, cfg.jobs
	ka, err := loadKnowledgeAssets()
	if err != nil {
		return err
	}
	master := ka.Masters.Resolve(jobConfig.MasterID)
	if jobConfig.Enabled && jobConfig.MasterID != "" && master.ID != jobConfig.MasterID {
		return errors.New("RADAR_JOBS_CONFIG 中的大师不存在")
	}
	jobConfig.MasterID = master.ID
	skills, err := agent.LoadSkillsDir("skills", true)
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

	// 2：装配业务依赖。此阶段构造任务，但保留其启动权在入口。
	var encoder *retrieval.Encoder
	if ka.DataDir != "" && ka.DataDir != "built-in-seed" {
		encoder = &retrieval.Encoder{DataDir: ka.DataDir}
		defer encoder.Close()
	}
	marketClient := market.NewClient()
	marketClient.SetQuoteStore(db)
	defer marketClient.WaitForQuotes()
	if tsDB != nil {
		marketClient.SetIntradayRecorder(tsDB.SaveOnDemandIntraday)
	}
	if mktCfg.Provider != "free" && mktCfg.FuyaoAPIKey != "" {
		marketClient.SetFuyaoAPIKey(mktCfg.FuyaoAPIKey)
		slog.Info("已启用同花顺扶摇官方行情主源", "quote_fallback", "tencent")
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
	external, err := jin10.NewService(jobConfig.Jin10, cfg.jin10Token, db)
	if err != nil {
		slog.Warn("金十配置不可用，继续启动 A 股服务", "error", err)
	}
	radarSvc.External = external
	if external != nil && tsDB != nil {
		external.SetQuoteHistory(tsDB.SaveExternalQuote)
	}
	marketClient.SetBreakerConfig(jobConfig.MarketBreaker)
	marketClient.SetPublicSourceLimits(jobConfig.PublicSourceWorkers, time.Duration(jobConfig.PublicSourceGapMS)*time.Millisecond)
	radarSvc.ModelBreaker = &infra.Breaker{Config: jobConfig.ModelBreaker}
	notifier, err := radarjobs.NewFeishu(jobConfig, db, cfg.feishuID, cfg.feishuSecret, cfg.feishuRecipient)
	if err != nil {
		return err
	}
	if notifier != nil {
		radarSvc.SaveReviewedReport = notifier.SaveReview
	}
	// 关闭信号先排空 HTTP；请求仍可订阅在途任务，随后由入口关闭任务。
	workerCtx, cancelWorkers := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWorkers()
	jobs := radarjobs.New(workerCtx, radarSvc, jobConfig)
	poolService := buildPoolService(db, marketClient, ka.Masters, encoder, inference, tsDB)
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
		External:     external,
		Pools:        poolService,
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

	// 3：完整装配并占用端口后再启动后台任务。
	server := http.Server{
		Addr: listenAddr(),
		Handler: api.NewRouter(api.Deps{
			FrontendFS:    assets,
			HTTPAccess:    cfg.httpAccess,
			Store:         db,
			Watchlist:     db,
			Portfolio:     db,
			RadarStore:    db,
			MarketClient:  marketClient,
			External:      external,
			TSStore:       tsDB,
			Radar:         radarSvc,
			RadarJobs:     jobs,
			RadarNotifier: notifier,
			Pools:         poolService,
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
	if ctx.Err() != nil {
		return nil
	}
	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	if ctx.Err() != nil {
		return nil
	}

	stopExternal := func() {}
	if external != nil {
		jin10Sentinel := radarjobs.NewJin10Sentinel(jobConfig, db, radarSvc, notifier)
		external.SetOnPublish(jin10Sentinel.HandlePublish)
		stopExternal = external.Start(workerCtx)
	}
	stopNotifier := func() {}
	if notifier != nil {
		stopNotifier = notifier.Start(workerCtx)
	}
	holdingWatcher := radarjobs.NewHoldingWatcher(jobConfig, db, marketClient, radarSvc, notifier)
	stopHoldingWatcher := holdingWatcher.Start(workerCtx)
	stopRadarSchedule := jobs.Start(jobConfig, marketClient, radarjobs.CatchupDeps{
		LatestRadarDate: func(ctx context.Context, masterID string) string {
			rec, err := db.LatestRadarReport(ctx, masterID)
			if err != nil {
				return ""
			}
			return rec.TradeDate
		},
		LatestPoolDate: func(ctx context.Context) string {
			dates, _, err := db.PoolDates(ctx)
			if err != nil || len(dates) == 0 {
				return ""
			}
			return dates[0]
		},
		SyncPools: poolService.SyncRecentPools,
		Notifier:  notifier,
	})
	defer func() {
		stopHoldingWatcher()
		stopRadarSchedule()
		jobs.Close()
		stopNotifier()
		stopExternal()
	}()

	return serveGracefully(ctx, &server, listener,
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
}
