package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"stock-dojo/internal/knowledge"
)

func TestCorpusMigrationAndFailedReplacementPreserveIndex(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	legacy, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	goose.SetBaseFS(migrations)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpToContext(ctx, legacy, "migrations", 14); err != nil {
		t.Fatal(err)
	}
	row := Passage{Source: knowledge.Source{ID: "lesson:1", Title: "弱势承接", Text: "承接观察"}, Searchable: true}
	if err := (&Store{db: legacy}).Replace(ctx, map[string]Passage{"lesson:1": row}); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Replace(ctx, map[string]Passage{"first": row, "duplicate": row}); err == nil {
		t.Fatal("重复片段写入应触发事务回滚")
	}
	got, err := db.SearchCourseForMaster(ctx, knowledge.DefaultMasterID, "承接", "lesson")
	if err != nil || len(got) != 1 || got[0].ID != row.ID {
		t.Fatalf("升级与失败重建后未能查询旧全文索引: %+v %v", got, err)
	}
}
