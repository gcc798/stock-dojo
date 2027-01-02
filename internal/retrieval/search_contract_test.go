package retrieval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"stock-dojo/internal/knowledge"
)

type fakeRepo struct {
	rows map[string]knowledge.Source
	hits []knowledge.Source
}

func (f fakeRepo) Lookup(_ context.Context, id string) (knowledge.Source, error) {
	row, ok := f.rows[id]
	if !ok {
		return knowledge.Source{}, knowledge.ErrMissing
	}
	return row, nil
}

func (f fakeRepo) Search(_ context.Context, _ string) ([]knowledge.Source, error) {
	return f.hits, nil
}

func (f fakeRepo) SearchCourse(_ context.Context, _ string, course string) ([]knowledge.Source, error) {
	var out []knowledge.Source
	for _, row := range f.hits {
		if course == "" || strings.HasPrefix(row.ID, course+":") {
			out = append(out, row)
		}
	}
	return out, nil
}

func TestSearchPreservesMixedOrderAndKeywordFallback(t *testing.T) {
	program := filepath.Join(t.TempDir(), "encoder")
	script := "#!/bin/sh\nwhile IFS= read -r query; do\n  printf '%s\\n' '[\"b:9\",\"a:0\",\"d:4\",\"other:0\",\"stale:0\",\"a:9\"]'\ndone\n"
	if err := os.WriteFile(program, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STOCK_DOJO_PYTHON", program)
	encoder := &Encoder{}
	defer encoder.Close()
	sources := []knowledge.Source{
		{ID: "a:0", Title: "资料甲", MasterID: "selected"},
		{ID: "b:9", Title: "资料乙", MasterID: "selected"},
		{ID: "c:1", Title: "资料丙", MasterID: "selected"},
		{ID: "other:0", Title: "其他大师", MasterID: "other"},
		{ID: "a:2", Title: "资料甲", MasterID: "selected"},
		{ID: "a:3", Title: "资料甲", MasterID: "selected"},
		{ID: "a:1", Title: "资料甲", MasterID: "selected"},
		{ID: "d:4", Title: "语义独有", MasterID: "selected"},
	}
	repo := fakeRepo{rows: map[string]knowledge.Source{}, hits: sources[:6]}
	for _, source := range sources {
		repo.rows[source.ID] = source
	}
	type search func() ([]knowledge.Source, string, error)
	check := func(run search, notice string, want ...string) {
		t.Helper()
		rows, gotNotice, err := run()
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		if err != nil || gotNotice != notice || !slices.Equal(ids, want) {
			t.Fatalf("检索契约异常: ids=%v notice=%q err=%v, 预期 %v %q", ids, gotNotice, err, want, notice)
		}
	}
	diverse := func() ([]knowledge.Source, string, error) {
		return SearchDiverseForMaster(t.Context(), repo, encoder, "selected", "平台和承接")
	}
	course := func() ([]knowledge.Source, string, error) {
		return SearchCourse(t.Context(), repo, encoder, "平台和承接", "a")
	}
	check(diverse, "本地知识混合检索", "a:0", "b:9", "c:1", "d:4", "a:2", "a:1")
	check(course, "本地混合检索（含相邻原段）", "a:0", "a:2", "a:3", "a:1")

	encoder.mu.Lock()
	defer encoder.mu.Unlock()
	// fallback 关键词降级预期提示
	const fallback = "语义检索暂不可用，已使用关键词检索。"
	check(diverse, fallback, "a:0", "b:9", "c:1", "a:2", "a:1")
	check(course, fallback, "a:0", "a:2", "a:3")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := SearchCourse(ctx, repo, encoder, "平台和承接", "a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("取消请求应保留取消错误: %v", err)
	}
}

func TestSearchCourseWithoutEncoderFallsBack(t *testing.T) {
	row := knowledge.Source{ID: "a:0", Title: "资料甲"}
	repo := fakeRepo{hits: []knowledge.Source{row}}
	got, notice, err := SearchCourse(t.Context(), repo, nil, "资料甲", "a")
	if err != nil || !slices.Equal(got, []knowledge.Source{row}) || notice != "语义检索暂不可用，已使用关键词检索。" {
		t.Fatalf("关闭编码器后的单课查询异常: %+v %q %v", got, notice, err)
	}
}
