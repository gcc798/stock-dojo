// Package tsstore 基于 DuckDB 管理盘中分钟分时、看板刷新轨迹与第三方接口耗时等时序分析数据。
package tsstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	_ "github.com/duckdb/duckdb-go/v2"
	"stock-dojo/internal/utils"
)

// Store 封装单连接串行保护的 DuckDB 时序分析库，负责高频分时序列与看板历史快照的高效批量落库与聚合查询。
type Store struct {
	traceWrites utils.TaskDrain // 关闭数据库前等待已接受的异步追踪写入
	db          *sql.DB         // DuckDB 数据库连接句柄
	mu          sync.Mutex      // 保护批量事务写入与表维护，避免多协程并发写锁竞争
	path        string          // 数据库文件路径（测试可为 :memory:）
}

// Open 初始化 DuckDB 时序分析库并建表（不设置物理外键或 CHECK 约束）；path 为 ":memory:" 时创建内存库。
func Open(ctx context.Context, path string) (*Store, error) {
	if path != "" && path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("创建时序库目录 %s: %w", dir, err)
			}
		}
	}
	db, err := sql.Open("duckdb", path)
	if err != nil {
		return nil, fmt.Errorf("打开 DuckDB 时序库 %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if err := s.initSchema(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭底层 DuckDB 连接并释放文件句柄。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	s.traceWrites.StopAndWait()
	return s.db.Close()
}
