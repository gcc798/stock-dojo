// Package store 管理可重建的本地样本索引。
package store

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
	"gpjjv2/internal/lesson"
	"io"
	"os"
	"strings"
	"unicode"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store 管理单连接 SQLite 检索库。
type Store struct{ db *sql.DB }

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
	return &Store{db}, nil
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

// Load 对照原文件修订与段落散列，校验卡片后才允许更新索引。
func Load(dir string, cards []lesson.Card, variants map[string]string) (map[string]lesson.Source, error) {
	var docs []struct{ ID, Path, SHA256 string }
	raw, err := os.ReadFile(dir + "/sources.json")
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &docs); err != nil {
		return nil, err
	}
	paths := map[string]string{}
	for _, d := range docs {
		paths[d.ID] = d.Path
	}
	f, err := os.Open(dir + "/sample.jsonl")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readSample(f, paths, cards, variants)
}
func readSample(f io.Reader, paths map[string]string, cards []lesson.Card, variants map[string]string) (map[string]lesson.Source, error) {
	rows := map[string]lesson.Source{}
	verified := map[string]string{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 2<<20)
	for scanner.Scan() {
		var r struct {
			lesson.Source
			Searchable bool
			SHA256     string
			Revision   string `json:"source_sha256"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return nil, err
		}
		uid, _, ok := strings.Cut(r.ID, ":")
		if !r.Searchable || variants[uid] != "" {
			continue
		}
		if !ok || paths[uid] == "" || rows[r.ID].ID != "" || fmt.Sprintf("%x", sha256.Sum256([]byte(r.Text))) != r.SHA256 {
			return nil, fmt.Errorf("段落异常 %s", r.ID)
		}
		if verified[uid] == "" {
			raw, err := os.ReadFile("素材/逐课语料/" + paths[uid])
			if err != nil {
				return nil, err
			}
			verified[uid] = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		if verified[uid] != r.Revision {
			return nil, fmt.Errorf("原课已变更 %s", uid)
		}
		rows[r.ID] = r.Source
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(cards) == 0 {
		return nil, fmt.Errorf("样本或教学卡为空")
	}
	for _, c := range cards {
		if err := lesson.Check(c, rows); err != nil {
			return nil, err
		}
	}
	return rows, nil
}
func tokens(text string) []string {
	var words []string
	var prev rune
	for _, r := range text {
		if !unicode.Is(unicode.Han, r) {
			prev = 0
			continue
		}
		if prev != 0 {
			words = append(words, string([]rune{prev, r}))
		}
		prev = r
	}
	return words
}

// Replace 在一个事务内替换原段和全文索引，失败时恢复上一版本。
func (s *Store) Replace(ctx context.Context, rows map[string]lesson.Source) error {
	if len(rows) == 0 {
		return fmt.Errorf("拒绝空索引")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM search; DELETE FROM passages"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err = tx.ExecContext(ctx, "INSERT INTO passages VALUES(?,?,?,?,?)", r.ID, r.Title, r.Marker, r.Line, r.Text); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO search VALUES(?,?,?)", r.ID, strings.Join(tokens(r.Title), " "), strings.Join(tokens(r.Text), " ")); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Lookup 按稳定原段号返回证据。
func (s *Store) Lookup(ctx context.Context, id string) (lesson.Source, error) {
	var r lesson.Source
	err := s.db.QueryRowContext(ctx, "SELECT * FROM passages WHERE id=?", id).Scan(&r.ID, &r.Title, &r.Marker, &r.Line, &r.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return r, lesson.ErrMissing
	}
	return r, err
}

// Search 返回相关度最高的三十条原文，排除常见问句片段。
func (s *Store) Search(ctx context.Context, q string) ([]lesson.Source, error) {
	q = strings.NewReplacer("什么是", " ", "是什么", " ", "为什么", " ", "如何", " ", "请问", " ", "怎么", " ", "一下", " ", "可以", " ").Replace(q)
	words := tokens(q)
	if len(words) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.* FROM search JOIN passages p ON p.id=search.id WHERE search MATCH ? ORDER BY bm25(search,0,2,1),p.id LIMIT 30`, strings.Join(words, " OR "))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []lesson.Source
	for rows.Next() {
		var r lesson.Source
		if err = rows.Scan(&r.ID, &r.Title, &r.Marker, &r.Line, &r.Text); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}
