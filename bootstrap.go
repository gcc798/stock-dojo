package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
	"stock-dojo/internal/tsstore"
)

// openDatabase 确保数据目录与本地 SQLite 文件权限为 0600，执行 Goose 迁移并在单事务内刷新知识索引。
func openDatabase(ctx context.Context, dbPath string, rows map[string]store.Passage) (*store.Store, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建数据目录 %s: %w", dir, err)
		}
	}
	file, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Chmod(0600); err != nil {
		file.Close()
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	db, err := store.Open(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	if err = db.Replace(ctx, rows); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func listenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("STOCK_DOJO_ADDR")); addr != "" {
		return addr
	}
	return "127.0.0.1:8787"
}

// buildPoolService 装配票池行情与大师知识库，复用同一个 SQLite 和行情客户端。
func buildPoolService(db *store.Store, client *market.Client, masters *knowledge.MasterRegistry, encoder *retrieval.Encoder, inference llm.Inference, tsDB *tsstore.Store) *pools.Service {
	eval := &pools.Evaluator{Masters: masters, Repo: db, Encoder: encoder, Inference: inference}
	if tsDB != nil {
		eval.OnTrace = tsDB.SaveLLMTraceAsync
	}
	return &pools.Service{
		Store: db, Market: client, Watchlist: db,
		AI: eval,
	}
}
