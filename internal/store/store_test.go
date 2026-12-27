package store

import (
	"gpjjv2/internal/lesson"
	"testing"
)

func TestReplace(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := lesson.Source{ID: "a:1", Title: "题材", Text: "观察板块梯队"}
	for range 2 {
		if err = db.Replace(ctx, map[string]lesson.Source{"a": r}); err != nil {
			t.Fatal(err)
		}
	}
	if db.Replace(ctx, map[string]lesson.Source{"a": r, "b": r}) == nil {
		t.Fatal("重复键应回滚")
	}
	rows, err := db.Search(ctx, "板块梯队")
	if err != nil || len(rows) != 1 || rows[0] != r {
		t.Fatal(rows, err)
	}
	if err = db.Replace(ctx, map[string]lesson.Source{"c": {ID: "b:1", Text: "其他"}}); err != nil {
		t.Fatal(err)
	}
	rows, err = db.Search(ctx, "板块梯队")
	if err != nil || len(rows) > 0 {
		t.Fatal(rows, err)
	}
}

func TestHistoryIndependent(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	chat := lesson.Chat{ID: "sample", Turns: []lesson.Turn{{Question: "原始问题"}}}
	for _, q := range []string{"第一次", "第二次"} {
		chat.Turns[0].Question = q
		if err = db.Save(ctx, chat); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Replace(ctx, map[string]lesson.Source{"a": {ID: "a:1", Text: "课程"}}); err != nil {
		t.Fatal(err)
	}
	history, err := db.History(ctx)
	if err != nil || len(history) != 1 || history[0].Turns[0].Question != "第二次" {
		t.Fatal(history, err)
	}
	if err = db.Remove(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}
	history, err = db.History(ctx)
	if err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
}
