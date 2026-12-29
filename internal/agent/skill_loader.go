package agent

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
)

// LoadSkillsDir 扫描磁盘 skills 目录，按行业标准仅加载各 SKILL.md 的元数据索引；正文在对话命中时按需加载并支持修改热更新。
func LoadSkillsDir(dir string, enableMarket bool) (*SkillRegistry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取技能目录 %s: %w", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	reg := NewSkillRegistry()
	for _, name := range names {
		path := filepath.Join(dir, name, "SKILL.md")
		info, statErr := os.Stat(path)
		if statErr != nil || info.IsDir() {
			continue
		}
		meta, err := parseSkillMetadata(path)
		if err != nil {
			return nil, fmt.Errorf("解析技能文件 %s: %w", path, err)
		}
		if !enableMarket && meta.RequiresMarket {
			continue
		}
		if !meta.AlwaysActive {
			meta.Match = buildMetadataMatcher(meta)
		}
		reg.Register(meta)
	}
	if len(reg.All()) == 0 {
		return nil, fmt.Errorf("技能目录 %s 未发现有效 SKILL.md", dir)
	}
	return reg, nil
}

// parseSkillMetadata 仅提取 SKILL.md 的 YAML Frontmatter 元数据，不把完整正文常驻内存或提前注入提示词。
func parseSkillMetadata(path string) (Skill, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, err
	}
	frontmatter, _, err := splitSkillFrontmatter(string(raw))
	if err != nil {
		return Skill{}, err
	}
	skill := Skill{FilePath: path}
	for _, line := range strings.Split(frontmatter, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		switch key {
		case "id":
			skill.ID = val
		case "name":
			skill.Name = val
		case "description":
			skill.Description = val
		case "always_active":
			skill.AlwaysActive = strings.EqualFold(val, "true")
		case "requires_market":
			skill.RequiresMarket = strings.EqualFold(val, "true")
		case "match_stock_code":
			skill.MatchStockCode = strings.EqualFold(val, "true")
		case "tools":
			skill.ToolNames = splitCSV(val)
		case "cues":
			skill.Cues = splitCSV(val)
		case "exclude_cues":
			skill.ExcludeCues = splitCSV(val)
		}
	}
	if skill.ID == "" || skill.Name == "" || skill.Description == "" {
		return Skill{}, fmt.Errorf("缺少必填元数据 id/name/description")
	}
	return skill, nil
}

// readSkillBody 读取 SKILL.md 去除 Frontmatter 后的完整正文指引，供按需加载与热更新使用。
func readSkillBody(path string) (string, time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", time.Time{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", time.Time{}, err
	}
	_, body, err := splitSkillFrontmatter(string(raw))
	if err != nil {
		return "", time.Time{}, err
	}
	return strings.TrimSpace(body), info.ModTime(), nil
}

func splitSkillFrontmatter(content string) (string, string, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", "", fmt.Errorf("SKILL.md 必须以 --- Frontmatter 开头")
	}
	rest := normalized[4:]
	endIdx := strings.Index(rest, "\n---\n")
	if endIdx < 0 {
		return "", "", fmt.Errorf("SKILL.md 缺少结束 --- 分隔线")
	}
	return rest[:endIdx], rest[endIdx+5:], nil
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func buildMetadataMatcher(skill Skill) func(string, []knowledge.ChatMessage) bool {
	return func(question string, history []knowledge.ChatMessage) bool {
		if skill.MatchStockCode && market.ExtractCode(question) != "" {
			return true
		}
		if matchesCues(question, skill.Cues, skill.ExcludeCues) {
			return true
		}
		for i := len(history) - 1; i >= max(0, len(history)-4); i-- {
			if history[i].Role != "user" {
				continue
			}
			if skill.MatchStockCode && market.ExtractCode(history[i].Content) != "" {
				return true
			}
			if matchesCues(history[i].Content, skill.Cues, skill.ExcludeCues) {
				return true
			}
		}
		return false
	}
}

func matchesCues(text string, cues, exclude []string) bool {
	for _, ex := range exclude {
		if ex != "" && strings.Contains(text, ex) {
			return false
		}
	}
	for _, cue := range cues {
		if cue != "" && strings.Contains(text, cue) {
			return true
		}
	}
	return false
}

// loadSkillInstructionsCached 按文件修改时间缓存并热加载磁盘 SKILL.md 正文，文件变更时自动刷新并打印中文日志。
func (r *SkillRegistry) loadSkillInstructionsCached(skill Skill) (string, error) {
	if skill.FilePath == "" {
		return skill.Instructions, nil
	}
	info, err := os.Stat(skill.FilePath)
	if err != nil {
		return "", fmt.Errorf("检查技能文件 %s: %w", skill.FilePath, err)
	}

	r.mu.RLock()
	cached, ok := r.bodyCache[skill.ID]
	r.mu.RUnlock()
	if ok && cached.modTime.Equal(info.ModTime()) {
		return cached.body, nil
	}

	body, modTime, err := readSkillBody(skill.FilePath)
	if err != nil {
		return "", fmt.Errorf("按需加载技能正文 %s: %w", skill.FilePath, err)
	}
	r.mu.Lock()
	if r.bodyCache == nil {
		r.bodyCache = map[string]cachedSkillBody{}
	}
	wasLoaded := ok
	r.bodyCache[skill.ID] = cachedSkillBody{body: body, modTime: modTime}
	r.mu.Unlock()

	if wasLoaded {
		slog.Info("技能热加载", "skill", skill.ID, "file", skill.FilePath)
	} else {
		slog.Debug("技能按需加载", "skill", skill.ID, "file", skill.FilePath)
	}
	return body, nil
}
