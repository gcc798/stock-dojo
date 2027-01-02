package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"stock-dojo/internal/infra"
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
		retentionDays := envPositiveInt("LOG_RETENTION_DAYS", infra.DefaultLogRetentionDays)
		maxSizeMB := envPositiveInt("LOG_MAX_SIZE_MB", infra.DefaultLogMaxSizeMB)
		maxBytes := int64(maxSizeMB) << 20

		fullWriter, fullErr := infra.NewDailyRotatingWriter(infra.DailyLogOptions{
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

			errWriter, errLogErr := infra.NewDailyRotatingWriter(infra.DailyLogOptions{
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
	handlers []slog.Handler // 接收同一条日志记录的各输出处理器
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
