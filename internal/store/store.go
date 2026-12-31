// Package store 管理可重建的本地课程索引。
package store

import (
	"context"
	"database/sql"
	"embed"

	_ "github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store 管理单连接 SQLite 检索库。
type Store struct {
	db *sql.DB // 底层 SQLite 数据库连接句柄（单连接串行化写入）
}

// Open 打开本机数据库并按版本执行嵌入式迁移。
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db}
	if err = s.migrateLegacyHistory(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func migrate(ctx context.Context, db *sql.DB) error {
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("sqlite3"); err != nil {
		return err
	}
	return goose.UpContext(ctx, db, "migrations")
}

// Close 关闭数据库连接。
func (s *Store) Close() error { return s.db.Close() }
