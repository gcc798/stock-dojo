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
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

// setupLogger 配置终端与磁盘双路结构化日志：默认落盘到 ~/.stock-dojo/logs/（按日切割全量日志 YYYY-MM-DD.log 与异常日志 error-YYYY-MM-DD.log），并返回退出前刷盘关闭函数。
func setupLogger() (func(), string) {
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

	handlers := []slog.Handler{
		&consoleHandler{
			out:        os.Stderr,
			level:      level,
			timeLayout: "15:04:05.000",
			mu:         &sync.Mutex{},
		},
	}

	var closers []io.Closer
	logDir := resolveLogDir(os.Getenv("LOG_DIR"))
	if logDir != "" {
		retentionDays := envPositiveInt("LOG_RETENTION_DAYS", utils.DefaultLogRetentionDays)
		maxSizeMB := envPositiveInt("LOG_MAX_SIZE_MB", utils.DefaultLogMaxSizeMB)
		maxBytes := int64(maxSizeMB) << 20

		fullWriter, fullErr := utils.NewDailyRotatingWriter(utils.DailyLogOptions{
			Dir:           logDir,
			Prefix:        "",
			Ext:           ".log",
			SymlinkName:   "current.log",
			MaxSizeBytes:  maxBytes,
			RetentionDays: retentionDays,
		})
		if fullErr != nil {
			fmt.Fprintf(os.Stderr, "初始化全量磁盘日志失败（仅输出终端）: %v\n", fullErr)
			logDir = ""
		} else {
			closers = append(closers, fullWriter)
			handlers = append(handlers, &consoleHandler{
				out:        fullWriter,
				level:      level,
				timeLayout: "2006-01-02 15:04:05.000",
				mu:         &sync.Mutex{},
			})

			errWriter, errLogErr := utils.NewDailyRotatingWriter(utils.DailyLogOptions{
				Dir:           logDir,
				Prefix:        "error-",
				Ext:           ".log",
				SymlinkName:   "error.log",
				MaxSizeBytes:  maxBytes,
				RetentionDays: retentionDays,
			})
			if errLogErr != nil {
				fmt.Fprintf(os.Stderr, "初始化异常磁盘日志失败: %v\n", errLogErr)
			} else {
				closers = append(closers, errWriter)
				handlers = append(handlers, &consoleHandler{
					out:        errWriter,
					level:      slog.LevelWarn,
					timeLayout: "2006-01-02 15:04:05.000",
					mu:         &sync.Mutex{},
				})
			}
		}
	}

	if len(handlers) == 1 {
		slog.SetDefault(slog.New(handlers[0]))
	} else {
		slog.SetDefault(slog.New(&multiHandler{handlers: handlers}))
	}

	cleanup := func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}
	return cleanup, logDir
}

func resolveLogDir(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "off") || strings.EqualFold(trimmed, "false") || trimmed == "none" {
		return ""
	}
	if trimmed == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return ""
		}
		return filepath.Join(home, ".stock-dojo", "logs")
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			if trimmed == "~" {
				return home
			}
			return filepath.Join(home, trimmed[2:])
		}
	}
	return trimmed
}

func envPositiveInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		return n
	}
	return fallback
}

// multiHandler 将单条 slog 记录分发到终端与多个按级别分流的磁盘日志处理器。
type multiHandler struct {
	handlers []slog.Handler
}

func (m *multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (m *multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var firstErr error
	for _, h := range m.handlers {
		if !h.Enabled(ctx, r.Level) {
			continue
		}
		if err := h.Handle(ctx, r.Clone()); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithAttrs(attrs)
	}
	return &multiHandler{handlers: next}
}

func (m *multiHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithGroup(name)
	}
	return &multiHandler{handlers: next}
}

// consoleHandler 将 slog 记录格式化为紧凑单行日志，自动前置 req_id 便于串联单次请求全链路。
type consoleHandler struct {
	out        io.Writer   // 日志输出目标（os.Stderr 或按日滚动文件）
	level      slog.Level  // 最低输出日志级别
	timeLayout string      // 时间格式（终端精简时分秒，磁盘含完整日期）
	mu         *sync.Mutex // 并发写入互斥锁，防止多线程日志行交错
	attrs      []slog.Attr // 通过 WithAttrs 预设的公共字段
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

	layout := h.timeLayout
	if layout == "" {
		layout = "15:04:05.000"
	}
	var b strings.Builder
	b.WriteString(r.Time.Format(layout))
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
	return &consoleHandler{out: h.out, level: h.level, timeLayout: h.timeLayout, mu: h.mu, attrs: merged}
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

// loadKnowledgeAssets 在启动监听前完成主语料、扩展知识库、多大师配置与专题目录的加载和核验。
// 当本机尚未准备 data/corpus-audit/ 语料（如首次克隆开源仓库）时，自动以 masters/ 中的思想框架与专题生成种子知识库开箱启动。
func loadKnowledgeAssets() (knowledgeAssets, error) {
	// 1：加载可选教学卡与版本复核清单。
	var catalog knowledge.Catalog
	var review struct{ Variants map[string]string }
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
	} else if os.Getenv("GPJJ_CORPUS_DIR") != "" {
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

// openDatabase 确保数据目录与本地 SQLite 文件权限为 0600，执行 Goose 迁移并在单事务内刷新知识索引。
func openDatabase(ctx context.Context, dbPath string, rows map[string]store.Passage) (*store.Store, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建数据目录 %s: %w", dir, err)
		}
	}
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

// buildPoolService 装配票池行情与大师知识库，复用同一个 SQLite 和行情客户端。
func buildPoolService(db *store.Store, client *market.Client, masters *knowledge.MasterRegistry, encoder *retrieval.Encoder, inference retrieval.Inference) *pools.Service {
	return &pools.Service{
		Store: db, Market: client, Watchlist: db,
		AI: &pools.Evaluator{Masters: masters, Repo: db, Encoder: encoder, Inference: inference},
	}
}
