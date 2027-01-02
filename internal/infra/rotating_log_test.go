package infra

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDailyRotatingWriterRolloverAndRetention(t *testing.T) {
	dir := t.TempDir()
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	start := time.Date(2026, 12, 30, 10, 0, 0, 0, tz)
	var offset atomic.Int64

	// 预先放一个 40 天前的过期日志文件，验证启动清理会删掉它而不误删其他前缀。
	expired := filepath.Join(dir, "2026-11-15.log")
	if err := os.WriteFile(expired, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}

	w, err := NewDailyRotatingWriter(DailyLogOptions{
		Dir:           dir,
		Prefix:        "",
		SymlinkName:   "current.log",
		MaxSizeBytes:  64,
		RetentionDays: 30,
		Now:           func() time.Time { return start.Add(time.Duration(offset.Load())) },
	})
	if err != nil {
		t.Fatalf("初始化按日滚动日志失败: %v", err)
	}
	defer w.Close()

	if _, statErr := os.Stat(expired); !os.IsNotExist(statErr) {
		t.Fatalf("预期过期日志 %s 已被自动清理", expired)
	}

	// 1：当日首次写入生成 2026-12-30.log 并更新 current.log 软链接。
	if _, err := w.Write([]byte("line-1-hello-world\n")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(w.CurrentPath(), "2026-12-30.log") {
		t.Fatalf("预期当日文件为 2026-12-30.log，实际 %s", w.CurrentPath())
	}
	target, err := os.Readlink(filepath.Join(dir, "current.log"))
	if err != nil || target != "2026-12-30.log" {
		t.Fatalf("current.log 软链接预期指向 2026-12-30.log，实际 %q err=%v", target, err)
	}

	// 2：超过 64 字节触发同日序号切分 2026-12-30.1.log。
	if _, err := w.Write([]byte(strings.Repeat("x", 60) + "\n")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(w.CurrentPath(), "2026-12-30.1.log") {
		t.Fatalf("预期超体积切分为 2026-12-30.1.log，实际 %s", w.CurrentPath())
	}

	// 3：跨自然日推进到 2026-12-31，自动滚动为 2026-12-31.log 并刷新软链接。
	offset.Add(int64(24 * time.Hour))
	if _, err := w.Write([]byte("next-day-line\n")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(w.CurrentPath(), "2026-12-31.log") {
		t.Fatalf("跨日后预期滚动为 2026-12-31.log，实际 %s", w.CurrentPath())
	}
	target, err = os.Readlink(filepath.Join(dir, "current.log"))
	if err != nil || target != "2026-12-31.log" {
		t.Fatalf("跨日后 current.log 软链接预期指向 2026-12-31.log，实际 %q err=%v", target, err)
	}
}
