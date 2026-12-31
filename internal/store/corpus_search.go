package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"

	"stock-dojo/internal/knowledge"
)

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

// Lookup 按稳定片段号返回知识依据。
func (s *Store) Lookup(ctx context.Context, id string) (knowledge.Source, error) {
	var r knowledge.Source
	err := s.db.QueryRowContext(ctx, "SELECT p.id, p.title, p.marker, p.line, p.body, COALESCE(m.clean,''), COALESCE(m.source_type,'transcript'), COALESCE(m.master_id,'laiquyouxin') FROM passages p LEFT JOIN passage_metadata m ON m.id=p.id WHERE p.id=?", id).
		Scan(&r.ID, &r.Title, &r.Marker, &r.Line, &r.Text, &r.Clean, &r.SourceType, &r.MasterID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, knowledge.ErrMissing
	}
	return r, err
}

// Search 返回相关度最高的三十条原文。点名课程时，完整标题优先于只包含该名字的长标题。
func (s *Store) Search(ctx context.Context, q string) ([]knowledge.Source, error) {
	return s.search(ctx, "", q, "")
}

// SearchCourse 将全文候选限制为已匹配教学卡的课程。
func (s *Store) SearchCourse(ctx context.Context, q, course string) ([]knowledge.Source, error) {
	return s.search(ctx, "", q, course)
}

// SearchForMaster 仅在指定大师的知识库内做全文检索，避免不同流派观点串味。
func (s *Store) SearchForMaster(ctx context.Context, masterID, q string) ([]knowledge.Source, error) {
	return s.search(ctx, masterID, q, "")
}

// SearchCourseForMaster 仅在指定大师知识库及指定课程范围内做全文检索。
func (s *Store) SearchCourseForMaster(ctx context.Context, masterID, q, course string) ([]knowledge.Source, error) {
	return s.search(ctx, masterID, q, course)
}

// search 在指定大师与课程范围内做全文排序，留空时不限。
func (s *Store) search(ctx context.Context, masterID, q, course string) ([]knowledge.Source, error) {
	title, date := knowledge.CourseReference(q)
	q = knowledge.CourseSearchText(q)
	q = strings.NewReplacer("什么是", " ", "是什么", " ", "为什么", " ", "如何", " ", "请问", " ", "怎么", " ", "一下", " ", "可以", " ").Replace(q)
	rows, err := s.rankPassages(ctx, masterID, q, course, title, date)
	if err == nil && len(rows) == 0 && title != "" && q != title {
		// 只有课名或正文没有全文命中时，仍可用课名确认版本，再交由向量排序。
		return s.rankPassages(ctx, masterID, title, course, title, date)
	}
	return rows, err
}

// rankPassages 按正文检索词排序，并保留显式指定的大师、课程与日期筛选。
func (s *Store) rankPassages(ctx context.Context, masterID, q, course, title, date string) ([]knowledge.Source, error) {
	var words []string
	seen := map[string]bool{}
	for _, word := range tokens(q) {
		if !seen[word] {
			words = append(words, word)
			seen[word] = true
		}
	}
	if len(words) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.id, p.title, p.marker, p.line, p.body, COALESCE(m.clean,''), COALESCE(m.source_type,'transcript'), COALESCE(m.master_id,'laiquyouxin')
		FROM search JOIN passages p ON p.id=search.id LEFT JOIN passage_metadata m ON m.id=p.id
		WHERE search MATCH ? AND instr(p.title,?)>0 AND instr(p.title,?)>0
		  AND (? = '' OR COALESCE(m.master_id,'laiquyouxin') = ?)
		  AND (? = '' OR instr(p.id, ? || ':') = 1)
		ORDER BY CASE WHEN ? <> '' AND (
			p.title = ? OR (p.title GLOB '[0-9]*月*日*' AND trim(substr(p.title,instr(p.title,'日')+1)) = ?)
		) THEN 0 ELSE 1 END,
		bm25(search,0,2,1),p.id LIMIT 30`, strings.Join(words, " OR "), title, date, masterID, masterID, course, course, title, title, title)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []knowledge.Source
	for rows.Next() {
		var r knowledge.Source
		if err = rows.Scan(&r.ID, &r.Title, &r.Marker, &r.Line, &r.Text, &r.Clean, &r.SourceType, &r.MasterID); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}
