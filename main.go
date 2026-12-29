package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"time"

	"gpjjv2/internal/agent"
	"gpjjv2/internal/market"
	"gpjjv2/internal/retrieval"
)

//go:embed web/dist
var assets embed.FS

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run 仅负责依赖装配、服务启动与信号优雅退出，不含具体业务逻辑。
func run() error {
	setupLogger()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// 1：加载推理配置与本地知识资产，并初始化数据库。
	inference, err := inferenceConfig(".env")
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

	// 2：加载磁盘技能目录、装配本机向量编码器、免费行情客户端、全局只读单例 Runtime 与会话上下文管理器。
	encoder := &retrieval.Encoder{DataDir: ka.DataDir}
	defer encoder.Close()
	marketClient := market.NewClient()
	skills, err := agent.LoadSkillsDir("skills", true)
	if err != nil {
		return err
	}
	tools := agent.NewToolRegistry()
	agent.RegisterDefaultTools(tools, agent.ToolDeps{
		Repo:         db,
		Registry:     db,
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

	// 3：装配 HTTP 路由并启动服务，收到退出信号后等待在途请求完成。
	server := http.Server{
		Addr: listenAddr(),
		Handler: newRouter(serverDeps{
			Store:      db,
			Catalog:    ka.Catalog,
			Masters:    ka.Masters,
			Mind:       ka.Mind,
			Topics:     ka.Topics,
			Count:      len(ka.Rows),
			Encoder:    encoder,
			Inference:  inference,
			Tools:      tools,
			Skills:     skills,
			Runtime:    runtime,
			ContextMgr: contextMgr,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      180 * time.Second,
	}
	return serveGracefully(ctx, &server, ka, inference, tools, skills)
}

func serveGracefully(ctx context.Context, server *http.Server, ka knowledgeAssets, inference retrieval.Inference, tools *agent.ToolRegistry, skills *agent.SkillRegistry) error {
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	slog.Info("服务已启动",
		"地址", "http://"+server.Addr,
		"模型", inference.Provider+"/"+inference.Model,
		"思考", yesNo(inference.Thinking),
		"大师", fmt.Sprintf("%d位", len(ka.Masters.All())),
		"知识库", fmt.Sprintf("%d条(扩展%d)", len(ka.Rows), ka.ExtraCount),
		"专题", fmt.Sprintf("%d个", len(ka.Topics)),
		"技能", fmt.Sprintf("%d个(skills)", len(skills.All())),
		"工具", fmt.Sprintf("%d个", len(tools.Specs(nil))),
		"语料", ka.DataDir,
	)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		slog.Info("服务正在关闭", "原因", "收到中断信号")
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
