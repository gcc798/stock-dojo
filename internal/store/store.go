// Package store 管理可重建的本地课程索引。
package store

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"github.com/pressly/goose/v3"
	"io"
	"os"
	"path/filepath"
	"stock-dojo/internal/knowledge"
	"strings"
	"unicode"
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

// Passage 将原文、清洗正文和检索资格一起写入同一版本。
type Passage struct {
	knowledge.Source          // 内嵌基础来源定位与原文文本字段
	Tags             []string // 审计与分类标签列表
	Disposition      string   // 语料审计处置结论（如 keep / duplicate）
	CanonicalID      string   // 若为重复副本，指向规范主文档的 ID
	Searchable       bool     // 是否允许进入全文检索与向量召回
}

// Load 核对原稿散列、发布清单和教学卡，并保留全量版中的归档原段。
func Load(dir string, catalog knowledge.Catalog, variants map[string]string) (map[string]Passage, error) {
	var docs []struct {
		ID, Path, SHA256 string
		Segments         int
	}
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
	f, err := os.Open(filepath.Join(dir, "corpus.jsonl"))
	full := err == nil
	if errors.Is(err, os.ErrNotExist) {
		f, err = os.Open(filepath.Join(dir, "sample.jsonl"))
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if full {
		var want int
		for _, doc := range docs {
			want += doc.Segments
		}
		rows, err := readCorpus(f, paths, catalog, variants, true)
		if err != nil {
			return nil, err
		}
		if len(rows) != want {
			return nil, fmt.Errorf("语料清单要求 %d 段，实际为 %d 段", want, len(rows))
		}
		return rows, nil
	}
	return readCorpus(f, paths, catalog, variants, false)
}

// readCorpus 在验证来源后装载原段。样本版沿用原有的检索资格，全量版同时保留归档项。
func readCorpus(f io.Reader, paths map[string]string, catalog knowledge.Catalog, variants map[string]string, full bool) (map[string]Passage, error) {
	rows := map[string]Passage{}
	citable := map[string]knowledge.Source{}
	verified := map[string]string{}
	sourceRoot, err := os.OpenRoot("素材/逐课语料")
	if err != nil {
		return nil, err
	}
	defer sourceRoot.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 2<<20)
	for scanner.Scan() {
		var r struct {
			Passage
			Normalized string `json:"clean"`
			Canonical  string `json:"canonical_id"`
			SHA256     string
			Revision   string `json:"source_sha256"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return nil, err
		}
		uid, _, ok := strings.Cut(r.ID, ":")
		if !full && (!r.Searchable || variants[uid] != "") {
			continue
		}
		if !ok || paths[uid] == "" || rows[r.ID].ID != "" || fmt.Sprintf("%x", sha256.Sum256([]byte(r.Text))) != r.SHA256 {
			return nil, fmt.Errorf("段落异常 %s", r.ID)
		}
		if verified[uid] == "" {
			raw, err := sourceRoot.ReadFile(paths[uid])
			if err != nil {
				return nil, err
			}
			verified[uid] = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		if verified[uid] != r.Revision {
			return nil, fmt.Errorf("原课已变更 %s", uid)
		}
		if full && (r.Normalized == "" || r.Canonical == "" || paths[r.Canonical] == "" || r.Searchable != (r.Disposition == "检索")) {
			return nil, fmt.Errorf("段落清洗或检索状态异常 %s", r.ID)
		}
		r.Clean = r.Normalized
		r.Source.Revision = r.Revision
		r.Source.SourceType = cmp.Or(r.Source.SourceType, "transcript")
		r.CanonicalID = cmp.Or(r.Canonical, uid)
		r.Disposition = cmp.Or(r.Disposition, "检索")
		rows[r.ID] = r.Passage
		if r.Searchable {
			citable[r.ID] = r.Source
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(citable) == 0 || len(catalog.Cards) == 0 {
		return nil, fmt.Errorf("可检索原段或教学卡为空")
	}
	for _, c := range catalog.Cards {
		if err := knowledge.Check(c, citable); err != nil {
			return nil, err
		}
	}
	for _, point := range catalog.Supplements {
		if !full && len(point.Evidence) > 0 && citable[point.Evidence[0].PassageID].ID == "" {
			continue
		}
		if err := point.Check("", citable); err != nil {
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

// LoadExtra 读取通过通用导入脚本写入的多来源扩展知识片段（文章、复盘、笔记等）；目录不存在时返回空映射。
func LoadExtra(dir string) (map[string]Passage, error) {
	path := filepath.Join(dir, "passages.jsonl")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	rows := map[string]Passage{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 2<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var r struct {
			ID          string   `json:"id"`
			Title       string   `json:"title"`
			Marker      string   `json:"marker"`
			Line        int      `json:"line"`
			Text        string   `json:"text"`
			Clean       string   `json:"clean"`
			MasterID    string   `json:"master_id"`
			SourceType  string   `json:"source_type"`
			Tags        []string `json:"tags"`
			SHA256      string   `json:"sha256"`
			CanonicalID string   `json:"canonical_id"`
			Searchable  bool     `json:"searchable"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("解析扩展知识片段失败: %w", err)
		}
		if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.Text) == "" {
			return nil, fmt.Errorf("扩展知识片段缺少必填字段: %q", r.ID)
		}
		if r.SHA256 != "" && fmt.Sprintf("%x", sha256.Sum256([]byte(r.Text))) != r.SHA256 {
			return nil, fmt.Errorf("扩展知识片段散列不匹配: %s", r.ID)
		}
		if _, dup := rows[r.ID]; dup {
			return nil, fmt.Errorf("扩展知识片段 ID 重复: %s", r.ID)
		}
		docID, _, _ := strings.Cut(r.ID, ":")
		rows[r.ID] = Passage{
			Source: knowledge.Source{
				ID:         r.ID,
				Title:      cmp.Or(r.Title, docID),
				Marker:     r.Marker,
				Line:       r.Line,
				Text:       r.Text,
				Clean:      cmp.Or(r.Clean, r.Text),
				MasterID:   cmp.Or(strings.TrimSpace(r.MasterID), knowledge.DefaultMasterID),
				SourceType: cmp.Or(r.SourceType, "note"),
			},
			Tags:        r.Tags,
			Disposition: "检索",
			CanonicalID: cmp.Or(r.CanonicalID, docID),
			Searchable:  r.Searchable,
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

// Replace 在一个事务内替换知识片段和全文索引，失败时恢复上一版本。
func (s *Store) Replace(ctx context.Context, rows map[string]Passage) error {
	if len(rows) == 0 {
		return fmt.Errorf("拒绝空索引")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM search; DELETE FROM passage_metadata; DELETE FROM passages"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err = tx.ExecContext(ctx, "INSERT INTO passages VALUES(?,?,?,?,?)", r.ID, r.Title, r.Marker, r.Line, r.Text); err != nil {
			return err
		}
		tags, err := json.Marshal(r.Tags)
		if err != nil {
			return err
		}
		sourceType := cmp.Or(r.SourceType, "transcript")
		masterID := cmp.Or(strings.TrimSpace(r.MasterID), knowledge.DefaultMasterID)
		if _, err = tx.ExecContext(ctx, "INSERT INTO passage_metadata(id, clean, tags_json, disposition, canonical_id, source_type, master_id) VALUES(?,?,?,?,?,?,?)",
			r.ID, r.Clean, string(tags), r.Disposition, r.CanonicalID, sourceType, masterID); err != nil {
			return err
		}
		if r.Searchable {
			if _, err = tx.ExecContext(ctx, "INSERT INTO search VALUES(?,?,?)", r.ID, strings.Join(tokens(r.Title), " "), strings.Join(tokens(cmp.Or(r.Clean, r.Text)), " ")); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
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
