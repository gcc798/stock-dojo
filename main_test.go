package main

import (
	"encoding/json"
	"gpjjv2/internal/lesson"
	"gpjjv2/internal/retrieval"
	"gpjjv2/internal/store"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestPilot(t *testing.T) {
	if _, err := os.Stat("data/corpus-audit/v1/sample.jsonl"); os.IsNotExist(err) {
		t.Skip("需要本地审计样本")
	}
	var catalog struct{ Cards []lesson.Card }
	var review struct{ Variants map[string]string }
	var questions []struct {
		ID, Question string
		Evidence     [][]string
	}
	for path, out := range map[string]any{"knowledge/cards.json": &catalog, "knowledge/review.json": &review, "evaluation/datasets/pilot-v1/questions.json": &questions} {
		if err := config(path, out); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.Load("data/corpus-audit/v1", catalog.Cards, review.Variants)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Replace(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	encoder := &retrieval.Encoder{}
	defer encoder.Close()
	handler := router(db, catalog.Cards, len(rows), encoder, retrieval.Inference{})
	for _, q := range questions {
		t.Run(q.ID, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"question": q.Question})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/ask", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			var a lesson.Answer
			if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &a) != nil {
				t.Fatal(res.Code)
			}
			if len(q.Evidence) == 0 && (len(a.Sources) > 0 || a.Title != "资料不足") {
				t.Fatal("误答边界题")
			}
			for _, group := range q.Evidence {
				if !slices.ContainsFunc(a.Sources, func(r lesson.Source) bool { return slices.Contains(group, r.ID) }) {
					t.Errorf("缺少证据 %v", group)
				}
			}
		})
	}
}
