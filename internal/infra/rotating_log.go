package infra

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 日志落盘目录、单文件体积与历史保留期的默认配置常量。
const (
	// DefaultLogRetentionDays 按自然日清理日志时的默认保留天数
	DefaultLogRetentionDays = 30
	// DefaultLogMaxSizeMB 日志切分的默认单文件上限，单位MB
	DefaultLogMaxSizeMB = 100
	// logDirPerm 日志目录的创建权限
	logDirPerm = 0o750
	// logFilePerm 日志文件的创建权限
	logFilePerm = 0o640
)

// DailyLogOptions 描述按自然日滚动日志写入器的目录、命名与保留策略。
type DailyLogOptions struct {
	Dir           string           // 日志落盘目录（自动创建）
	Prefix        string           // 文件名前缀（空字符串生成 YYYY-MM-DD.log；"error-" 生成 error-YYYY-MM-DD.log）
	Ext           string           // 文件扩展名，默认 ".log"
	SymlinkName   string           // 可选：指向当日最新文件的软链接名（如 "current.log" / "error.log"）
	MaxSizeBytes  int64            // 单文件最大字节数，超出后按序号切分；<=0 使用 DefaultLogMaxSizeMB
	RetentionDays int              // 历史日志保留天数，<=0 不自动清理
	Now           func() time.Time // 可选时钟注入（单测用），默认上海时间
}

// DailyRotatingWriter 是并发安全的按上海自然日自动滚动文件写入器，支持单文件体积保护、软链接更新与过期清理。
type DailyRotatingWriter struct {
	mu          sync.Mutex      // 保护当前输出文件及切换状态
	opts        DailyLogOptions // 日志目录、保留和切分设置
	tz          *time.Location  // 用于判定日志自然日的时区
	file        *os.File        // 当前接收日志的文件句柄
	currentDate string          // 当前日志文件所属自然日
	currentSeq  int             // 同日因容量切分递增的序号
	written     int64           // 当前日志文件已写入的字节数
}

// NewDailyRotatingWriter 初始化按日滚动日志写入器，立即确保目录存在并打开当日日志文件。
func NewDailyRotatingWriter(opts DailyLogOptions) (*DailyRotatingWriter, error) {
	if strings.TrimSpace(opts.Dir) == "" {
		return nil, fmt.Errorf("日志目录不能为空")
	}
	if opts.Ext == "" {
		opts.Ext = ".log"
	}
	if opts.MaxSizeBytes <= 0 {
		opts.MaxSizeBytes = DefaultLogMaxSizeMB << 20
	}
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().In(tz) }
	}
	if err := os.MkdirAll(opts.Dir, logDirPerm); err != nil {
		return nil, fmt.Errorf("创建日志目录 %s: %w", opts.Dir, err)
	}
	w := &DailyRotatingWriter{
		opts: opts,
		tz:   tz,
	}
	if err := w.rotateIfNeededLocked(0); err != nil {
		return nil, err
	}
	w.cleanupExpired()
	return w, nil
}

// Write 线程安全地写入日志字节；跨自然日或超出单文件体积上限时自动滚动切换文件。
func (w *DailyRotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.rotateIfNeededLocked(int64(len(p))); err != nil {
		return 0, err
	}
	n, err := w.file.Write(p)
	w.written += int64(n)
	return n, err
}

// Close 刷盘并关闭当前已打开的日志文件句柄。
func (w *DailyRotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	_ = w.file.Sync()
	err := w.file.Close()
	w.file = nil
	return err
}

// CurrentPath 返回当前正在写入的日志文件路径，便于启动日志展示与单测断言。
func (w *DailyRotatingWriter) CurrentPath() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return ""
	}
	return w.file.Name()
}

func (w *DailyRotatingWriter) rotateIfNeededLocked(incoming int64) error {
	today := w.opts.Now().In(w.tz).Format("2006-01-02")
	needDateRoll := w.file == nil || w.currentDate != today
	needSizeRoll := !needDateRoll && w.opts.MaxSizeBytes > 0 && w.written+incoming > w.opts.MaxSizeBytes
	if !needDateRoll && !needSizeRoll {
		return nil
	}

	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
	}

	seq := 0
	if needSizeRoll {
		seq = w.currentSeq + 1
	} else {
		// 当日首次打开或重启复用当日最新序号文件，避免重启覆盖已有日志。
		seq = w.findLatestSeqForDate(today)
	}

	name := w.fileName(today, seq)
	fullPath := filepath.Join(w.opts.Dir, name)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, logFilePerm)
	if err != nil {
		return fmt.Errorf("打开日志文件 %s: %w", fullPath, err)
	}
	var size int64
	if info, statErr := f.Stat(); statErr == nil {
		size = info.Size()
	}

	w.file = f
	w.currentDate = today
	w.currentSeq = seq
	w.written = size

	if w.opts.SymlinkName != "" {
		w.refreshSymlink(name)
	}
	if needDateRoll && w.opts.RetentionDays > 0 {
		go w.cleanupExpired()
	}
	return nil
}

func (w *DailyRotatingWriter) fileName(date string, seq int) string {
	if seq <= 0 {
		return w.opts.Prefix + date + w.opts.Ext
	}
	return fmt.Sprintf("%s%s.%d%s", w.opts.Prefix, date, seq, w.opts.Ext)
}

func (w *DailyRotatingWriter) findLatestSeqForDate(date string) int {
	entries, err := os.ReadDir(w.opts.Dir)
	if err != nil {
		return 0
	}
	bestSeq := 0
	prefix := w.opts.Prefix + date
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, w.opts.Ext) {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, prefix), w.opts.Ext)
		if mid == "" {
			continue
		}
		if strings.HasPrefix(mid, ".") {
			var seq int
			if _, scanErr := fmt.Sscanf(mid[1:], "%d", &seq); scanErr == nil && seq > bestSeq {
				bestSeq = seq
			}
		}
	}
	// 若最大序号文件本身已达到体积上限，顺延开下一序号文件。
	if info, err := os.Stat(filepath.Join(w.opts.Dir, w.fileName(date, bestSeq))); err == nil && info.Size() >= w.opts.MaxSizeBytes {
		return bestSeq + 1
	}
	return bestSeq
}

func (w *DailyRotatingWriter) refreshSymlink(targetFileName string) {
	linkPath := filepath.Join(w.opts.Dir, w.opts.SymlinkName)
	tmpLink := linkPath + ".tmp"
	_ = os.Remove(tmpLink)
	if err := os.Symlink(targetFileName, tmpLink); err != nil {
		return
	}
	_ = os.Rename(tmpLink, linkPath)
}

// cleanupExpired 删除超过 RetentionDays 的同前缀历史日志文件。
func (w *DailyRotatingWriter) cleanupExpired() {
	if w.opts.RetentionDays <= 0 {
		return
	}
	cutoffDate := w.opts.Now().In(w.tz).AddDate(0, 0, -w.opts.RetentionDays).Format("2006-01-02")
	entries, err := os.ReadDir(w.opts.Dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == w.opts.SymlinkName || !strings.HasPrefix(name, w.opts.Prefix) || !strings.HasSuffix(name, w.opts.Ext) {
			continue
		}
		rest := strings.TrimPrefix(name, w.opts.Prefix)
		if len(rest) < 10 {
			continue
		}
		datePart := rest[:10]
		if _, parseErr := time.Parse("2006-01-02", datePart); parseErr != nil {
			continue
		}
		// 仅删除严格匹配该前缀命名规则且日期早于保留截止日的文件。
		if datePart < cutoffDate {
			_ = os.Remove(filepath.Join(w.opts.Dir, name))
		}
	}
}
