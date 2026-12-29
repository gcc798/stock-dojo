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

	// 2：装配本机向量编码器、免费行情客户端以及 Agent 工具与技能注册表。
	encoder := &retrieval.Encoder{DataDir: ka.DataDir}
	defer encoder.Close()
	marketClient := market.NewClient()
	tools := agent.NewToolRegistry()
	agent.RegisterDefaultTools(tools, agent.ToolDeps{
		Repo:         db,
		Registry:     db,
		Encoder:      encoder,
		MarketClient: marketClient,
		Catalog:      ka.Catalog,
		Mind:         ka.Mind,
		Topics:       ka.Topics,
	})
	skills := agent.DefaultSkills(true)

	// 3：装配 HTTP 路由并启动服务，收到退出信号后等待在途请求完成。
	server := http.Server{
		Addr: listenAddr(),
		Handler: newRouter(serverDeps{
			Store:     db,
			Catalog:   ka.Catalog,
			Mind:      ka.Mind,
			Topics:    ka.Topics,
			Count:     len(ka.Rows),
			Encoder:   encoder,
			Inference: inference,
			Tools:     tools,
			Skills:    skills,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      180 * time.Second,
	}
	return serveGracefully(ctx, &server, ka, inference, tools)
}

func serveGracefully(ctx context.Context, server *http.Server, ka knowledgeAssets, inference retrieval.Inference, tools *agent.ToolRegistry) error {
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	slog.Info("服务已启动",
		"地址", "http://"+server.Addr,
		"模型", inference.Provider+"/"+inference.Model,
		"思考", yesNo(inference.Thinking),
		"知识库", fmt.Sprintf("%d条(扩展%d)", len(ka.Rows), ka.ExtraCount),
		"专题", fmt.Sprintf("%d个", len(ka.Topics)),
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
