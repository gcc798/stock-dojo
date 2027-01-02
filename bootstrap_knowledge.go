package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/store"
)

// knowledgeAssets 汇总启动期核验通过的全部本地知识资产与多大师配置。
type knowledgeAssets struct {
	DataDir    string                    // 当前生效的主语料目录路径
	Catalog    knowledge.Catalog         // 教学卡片与补充要点目录
	Masters    *knowledge.MasterRegistry // 多大师只读注册表（从 masters/ 加载）
	Mind       knowledge.Mind            // 默认大师第一人称思想总纲
	Topics     []knowledge.Topic         // 默认大师跨来源专题目录
	Rows       map[string]store.Passage  // 全量可入库的知识片段映射（按片段 ID 索引）
	ExtraCount int                       // 额外入库的多来源扩展知识片段数量
}

func config(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// loadKnowledgeAssets 在启动监听前完成主语料、扩展知识库、多大师配置与专题目录的加载和核验。
// 当本机尚未准备 data/corpus-audit/ 语料（如首次克隆开源仓库）时，自动以 masters/ 中的思想框架与专题生成种子知识库开箱启动。
func loadKnowledgeAssets() (knowledgeAssets, error) {
	// 1：加载可选教学卡与版本复核清单。
	var catalog knowledge.Catalog
	var review struct {
		Variants map[string]string // 主资料名称与已登记变体的映射
	}
	if err := config("knowledge/cards.json", &catalog); err != nil && !errors.Is(err, os.ErrNotExist) {
		return knowledgeAssets{}, err
	}
	if err := config("knowledge/review.json", &review); err != nil && !errors.Is(err, os.ErrNotExist) {
		return knowledgeAssets{}, err
	}

	// 2：定位并加载主知识库；首次克隆无本地语料时退回种子模式，同时合并多来源扩展知识库（文章、笔记、复盘等）。
	dataDir, err := corpusDir()
	if err != nil {
		return knowledgeAssets{}, err
	}
	rows := map[string]store.Passage{}
	loadedCorpus := false
	if _, statErr := os.Stat(filepath.Join(dataDir, "sources.json")); statErr == nil {
		rows, err = store.Load(dataDir, catalog, review.Variants)
		if err != nil {
			return knowledgeAssets{}, err
		}
		loadedCorpus = true
	} else if os.Getenv("STOCK_DOJO_CORPUS_DIR") != "" {
		return knowledgeAssets{}, fmt.Errorf("指定的语料目录无效(%s): %w", dataDir, statErr)
	} else {
		dataDir = "built-in-seed"
	}

	extraRows, err := store.LoadExtra("data/knowledge-extra")
	if err != nil {
		return knowledgeAssets{}, fmt.Errorf("读取扩展知识库失败: %w", err)
	}
	for id, passage := range extraRows {
		if _, conflict := rows[id]; conflict {
			return knowledgeAssets{}, fmt.Errorf("扩展知识片段与现有知识 ID 冲突: %s", id)
		}
		rows[id] = passage
	}

	// 3：从 masters/ 目录加载全部大师配置；全量语料模式下同步核验专题引用的原段存在性。
	fullCorpus := false
	if loadedCorpus {
		_, statErr := os.Stat(filepath.Join(dataDir, "corpus.jsonl"))
		fullCorpus = statErr == nil
	}
	var exists func(masterID, passageID string) bool
	if fullCorpus {
		exists = func(masterID, pid string) bool {
			p, ok := rows[pid]
			if !ok || !p.Searchable {
				return false
			}
			pm := p.MasterID
			if pm == "" {
				pm = knowledge.DefaultMasterID
			}
			return pm == masterID
		}
	}
	// 无本地审计语料时清空需要原段校验的卡片，避免冷启动校验失败。
	activeCatalog := catalog
	if !loadedCorpus {
		activeCatalog = knowledge.Catalog{}
	}
	masters, err := knowledge.LoadMastersDir("masters", activeCatalog, exists)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return knowledgeAssets{}, err
		}
		mind, topics, fallbackErr := loadMindAndTopics(rows, fullCorpus)
		if fallbackErr != nil {
			return knowledgeAssets{}, fallbackErr
		}
		def := knowledge.DefaultMaster()
		def.Mind = mind
		def.Topics = topics
		def.Catalog = activeCatalog
		masters = knowledge.NewMasterRegistry(def)
	}

	// 4：若无本地语料且尚未导入扩展文档，从每位大师的思想框架与专题生成开箱即用的内置种子片段。
	if len(rows) == 0 {
		rows = seedPassagesFromMasters(masters)
		slog.Info("未检测到本地语料目录，已自动启用内置种子知识库", "条数", len(rows))
	}

	counts := map[string]int{}
	for _, p := range rows {
		if !p.Searchable {
			continue
		}
		mid := p.MasterID
		if mid == "" {
			mid = knowledge.DefaultMasterID
		}
		counts[mid]++
	}
	masters.SetPassageCounts(counts)
	defMaster := masters.Default()

	return knowledgeAssets{
		DataDir:    dataDir,
		Catalog:    activeCatalog,
		Masters:    masters,
		Mind:       defMaster.Mind,
		Topics:     defMaster.Topics,
		Rows:       rows,
		ExtraCount: len(extraRows),
	}, nil
}

// seedPassagesFromMasters 在缺少本地逐字稿语料时，从各大师的 mind.json 与 topics.json 生成可检索种子片段，确保开箱即跑。
func seedPassagesFromMasters(masters *knowledge.MasterRegistry) map[string]store.Passage {
	rows := map[string]store.Passage{}
	for _, m := range masters.All() {
		idx := 0
		for _, layer := range m.Mind.Framework {
			text := strings.TrimSpace(layer.Layer + "：" + layer.Summary)
			if text == "" {
				continue
			}
			id := fmt.Sprintf("seed_%s:%d", m.ID, idx)
			idx++
			rows[id] = store.Passage{
				Source: knowledge.Source{
					ID:         id,
					Title:      m.Name + " · 思想框架",
					Marker:     layer.Layer,
					Line:       idx,
					Text:       text,
					Clean:      text,
					MasterID:   m.ID,
					SourceType: "note",
				},
				Tags:        []string{"框架", layer.Layer},
				Disposition: "种子",
				CanonicalID: "seed_" + m.ID,
				Searchable:  true,
			}
		}
		for _, topic := range m.Topics {
			var b strings.Builder
			b.WriteString(strings.TrimSpace(topic.Summary))
			for _, rule := range topic.Rules {
				if r := strings.TrimSpace(rule); r != "" {
					b.WriteString("\n- ")
					b.WriteString(r)
				}
			}
			text := strings.TrimSpace(b.String())
			if text == "" {
				continue
			}
			id := fmt.Sprintf("seed_%s:%d", m.ID, idx)
			idx++
			rows[id] = store.Passage{
				Source: knowledge.Source{
					ID:         id,
					Title:      topic.Name,
					Marker:     topic.Category,
					Line:       idx,
					Text:       text,
					Clean:      text,
					MasterID:   m.ID,
					SourceType: "note",
				},
				Tags:        append([]string{topic.Category}, topic.Keywords...),
				Disposition: "种子",
				CanonicalID: "seed_" + m.ID,
				Searchable:  true,
			}
		}
	}
	return rows
}

// loadMindAndTopics 读取默认大师思想总纲与专题目录；缺失时回退默认值以兼容精简环境。
func loadMindAndTopics(rows map[string]store.Passage, fullCorpus bool) (knowledge.Mind, []knowledge.Topic, error) {
	mind := knowledge.DefaultMind()
	if err := config("masters/laiquyouxin/mind.json", &mind); err != nil && !errors.Is(err, os.ErrNotExist) {
		return knowledge.Mind{}, nil, fmt.Errorf("读取思想总纲失败: %w", err)
	}
	var topicCatalog knowledge.TopicCatalog
	if err := config("masters/laiquyouxin/topics.json", &topicCatalog); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return mind, nil, nil
		}
		return knowledge.Mind{}, nil, fmt.Errorf("读取专题目录失败: %w", err)
	}
	var exists func(string) bool
	if fullCorpus {
		exists = func(id string) bool {
			p, ok := rows[id]
			return ok && p.Searchable
		}
	}
	if err := knowledge.ValidateTopics(topicCatalog.Topics, exists); err != nil {
		return knowledge.Mind{}, nil, err
	}
	return mind, topicCatalog.Topics, nil
}
