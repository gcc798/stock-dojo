package store

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"stock-dojo/internal/knowledge"
)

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
		ID, Path, SHA256 string // 对应记录的稳定标识，记录使用的文件路径或接口路径，发布清单记录的内容摘要
		Segments         int    // 发布侧记录的原文拆分片段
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
			Normalized string `json:"clean"`        // 供应商数据归一化后保留的值
			Canonical  string `json:"canonical_id"` // 是否选择为资料的规范版本
			SHA256     string // 发布清单记录的内容摘要
			Revision   string `json:"source_sha256"` // 该次发布清单记录的修订标识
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
			ID          string   `json:"id"`           // 对应记录的稳定标识
			Title       string   `json:"title"`        // 资讯、资料或对话的显示标题
			Marker      string   `json:"marker"`       // 关联课程原文的定位标记
			Line        int      `json:"line"`         // 关联原稿中的行号
			Text        string   `json:"text"`         // 展示、检索或追踪中的正文
			Clean       string   `json:"clean"`        // 清洗后的可检索正文
			MasterID    string   `json:"master_id"`    // 绑定或指定的大师标识
			SourceType  string   `json:"source_type"`  // 语料或上游证据的来源分类
			Tags        []string `json:"tags"`         // 片段或记录对应的标签列表
			SHA256      string   `json:"sha256"`       // 发布清单记录的内容摘要
			CanonicalID string   `json:"canonical_id"` // 同一资料规范版本的标识
			Searchable  bool     `json:"searchable"`   // 语料是否参与全文索引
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
