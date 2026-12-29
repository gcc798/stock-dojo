package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/store"
)

// setupLogger 配置简洁的终端结构化日志（通过 LOG_LEVEL=debug|info|warn|error 控制级别，默认 info）。
func setupLogger() {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LOG_LEVEL"))) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	// SetDefault 根据当前文件标志决定是否为标准 log 桥接采集调用位置，随后会清空标志。
	log.SetFlags(log.Flags() | log.Llongfile)
	slog.SetDefault(slog.New(&consoleHandler{
		out:   os.Stderr,
		level: level,
		mu:    &sync.Mutex{},
	}))
}

// consoleHandler 将 slog 记录格式化为紧凑单行终端日志，自动前置 req_id 便于串联单次请求全链路。
type consoleHandler struct {
	out   io.Writer   // 日志输出目标（默认 os.Stderr）
	level slog.Level  // 最低输出日志级别
	mu    *sync.Mutex // 并发写入互斥锁，防止多线程日志行交错
	attrs []slog.Attr // 通过 WithAttrs 预设的公共字段
}

// Enabled 判断给定日志级别是否达到当前输出阈值。
func (h *consoleHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.level
}

// Handle 将单条日志记录格式化为带调用位置的单行文本并线程安全地写入输出流。
func (h *consoleHandler) Handle(_ context.Context, r slog.Record) error {
	var reqID string
	var fields []string
	appendAttr := func(a slog.Attr) {
		a.Value = a.Value.Resolve()
		if a.Equal(slog.Attr{}) {
			return
		}
		if a.Key == "req_id" {
			if s := strings.TrimSpace(a.Value.String()); s != "" {
				reqID = s
			}
			return
		}
		val := strings.TrimSpace(a.Value.String())
		if val == "" {
			return
		}
		if strings.ContainsAny(val, " \t\n\"") {
			fields = append(fields, fmt.Sprintf("%s=%q", a.Key, val))
		} else {
			fields = append(fields, fmt.Sprintf("%s=%s", a.Key, val))
		}
	}
	for _, a := range h.attrs {
		appendAttr(a)
	}
	r.Attrs(func(a slog.Attr) bool {
		appendAttr(a)
		return true
	})

	var b strings.Builder
	b.WriteString(r.Time.Format("15:04:05.000"))
	b.WriteString(" [")
	b.WriteString(strings.ToLower(r.Level.String()))
	b.WriteString("] ")
	if reqID != "" {
		b.WriteByte('[')
		b.WriteString(reqID)
		b.WriteString("] ")
	}
	if src := r.Source(); src != nil && src.File != "" && src.Line > 0 {
		fmt.Fprintf(&b, "%s:%d ", src.File, src.Line)
	}
	b.WriteString(r.Message)
	if len(fields) > 0 {
		b.WriteString(" | ")
		b.WriteString(strings.Join(fields, " "))
	}
	b.WriteByte('\n')

	h.mu.Lock()
	_, err := io.WriteString(h.out, b.String())
	h.mu.Unlock()
	return err
}

// WithAttrs 返回附加了公共属性的新日志处理器，共享底层输出互斥锁。
func (h *consoleHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	merged = append(merged, h.attrs...)
	merged = append(merged, attrs...)
	return &consoleHandler{out: h.out, level: h.level, mu: h.mu, attrs: merged}
}

// WithGroup 保持单行扁平输出风格，不对属性键追加分组前缀。
func (h *consoleHandler) WithGroup(_ string) slog.Handler { return h }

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

// loadKnowledgeAssets 在启动监听前完成主语料、扩展知识库、思想总纲与跨来源专题的加载和核验。
func loadKnowledgeAssets() (knowledgeAssets, error) {
	// 1：加载教学卡与版本复核清单。
	var catalog knowledge.Catalog
	var review struct{ Variants map[string]string }
	if err := config("knowledge/cards.json", &catalog); err != nil {
		return knowledgeAssets{}, err
	}
	if err := config("knowledge/review.json", &review); err != nil {
		return knowledgeAssets{}, err
	}

	// 2：定位并加载主知识库与多来源扩展知识库（文章、笔记、复盘等）。
	dataDir, err := corpusDir()
	if err != nil {
		return knowledgeAssets{}, err
	}
	rows, err := store.Load(dataDir, catalog, review.Variants)
	if err != nil {
		return knowledgeAssets{}, err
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

	// 3：从 masters/ 目录加载全部大师配置并统计每位大师的知识片段数；缺失目录时兼容回退至单大师配置。
	_, statErr := os.Stat(dataDir + "/corpus.jsonl")
	fullCorpus := statErr == nil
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
	masters, err := knowledge.LoadMastersDir("masters", catalog, exists)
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
		def.Catalog = catalog
		masters = knowledge.NewMasterRegistry(def)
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
		Catalog:    catalog,
		Masters:    masters,
		Mind:       defMaster.Mind,
		Topics:     defMaster.Topics,
		Rows:       rows,
		ExtraCount: len(extraRows),
	}, nil
}

// loadMindAndTopics 读取作者第一人称思想总纲与跨来源专题；缺失时回退默认值以兼容精简环境。
func loadMindAndTopics(rows map[string]store.Passage, fullCorpus bool) (knowledge.Mind, []knowledge.Topic, error) {
	mind := knowledge.DefaultMind()
	if err := config("knowledge/mind.json", &mind); err != nil && !errors.Is(err, os.ErrNotExist) {
		return knowledge.Mind{}, nil, fmt.Errorf("读取思想总纲失败: %w", err)
	}
	var topicCatalog knowledge.TopicCatalog
	if err := config("knowledge/topics.json", &topicCatalog); err != nil {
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

// openDatabase 确保本地 SQLite 文件权限为 0600，执行 Goose 迁移并在单事务内刷新知识索引。
func openDatabase(ctx context.Context, dbPath string, rows map[string]store.Passage) (*store.Store, error) {
	file, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = file.Chmod(0600); err != nil {
		file.Close()
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	db, err := store.Open(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	if err = db.Replace(ctx, rows); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func listenAddr() string {
	if addr := strings.TrimSpace(os.Getenv("GPJJ_ADDR")); addr != "" {
		return addr
	}
	return "127.0.0.1:8787"
}
