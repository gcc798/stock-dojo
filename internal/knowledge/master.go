package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// DefaultMasterID 为默认内置大师标识，用于兼容历史会话与未标注归属的既有语料。
const DefaultMasterID = "laiquyouxin"

// MasterMeta 描述磁盘 masters/<id>/master.json 中的大师展示元数据。
type MasterMeta struct {
	ID        string `json:"id"`         // 大师唯一标识（如 laiquyouxin、trend_master）
	Name      string `json:"name"`       // 大师显示名称（如“来去由心”）
	Tagline   string `json:"tagline"`    // 一句话流派定位（如“短线情绪、龙头周期与大局观”）
	Default   bool   `json:"default"`    // 是否为平台默认选中的大师
	SortOrder int    `json:"sort_order"` // 前端大师切换器的展示排序权重（升序）
}

// Master 聚合单一位大师的完整只读配置与独立知识视图。
type Master struct {
	ID           string  // 大师唯一标识
	Name         string  // 大师显示名称
	Tagline      string  // 一句话流派定位说明
	Default      bool    // 是否为默认大师
	SortOrder    int     // 展示排序权重（升序）
	Mind         Mind    // 该大师的第一人称身份、说话风格、顶层思想框架与底线
	Topics       []Topic // 该大师自己的专题知识目录
	Catalog      Catalog // 可选：人工核验过的教学卡片与补充要点
	PassageCount int     // 已入库归属该大师的可检索知识片段总数
}

// MasterRegistry 保存启动期加载完成的全部大师配置；运行期只读，支持多并发无锁安全复用。
type MasterRegistry struct {
	order   []string          // 按 SortOrder 排好序的大师 ID 列表
	masters map[string]Master // 按大师 ID 索引的配置映射
	defID   string            // 默认大师 ID
}

// NewMasterRegistry 由一组大师配置构建只读注册表。
func NewMasterRegistry(list ...Master) *MasterRegistry {
	reg := &MasterRegistry{masters: map[string]Master{}}
	sorted := slices.Clone(list)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].SortOrder != sorted[j].SortOrder {
			return sorted[i].SortOrder < sorted[j].SortOrder
		}
		return sorted[i].ID < sorted[j].ID
	})
	for _, m := range sorted {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		if _, dup := reg.masters[m.ID]; !dup {
			reg.order = append(reg.order, m.ID)
		}
		reg.masters[m.ID] = m
		if m.Default || reg.defID == "" {
			reg.defID = m.ID
		}
	}
	if reg.defID == "" {
		def := DefaultMaster()
		reg.order = []string{def.ID}
		reg.masters[def.ID] = def
		reg.defID = def.ID
	}
	return reg
}

// DefaultMaster 返回保底的默认大师配置，确保轻量测试和无磁盘目录环境正常启动。
func DefaultMaster() Master {
	mind := DefaultMind()
	return Master{
		ID:        DefaultMasterID,
		Name:      mind.Identity.Name,
		Tagline:   "短线情绪、龙头周期与自上而下大局观",
		Default:   true,
		SortOrder: 1,
		Mind:      mind,
	}
}

// LoadMastersDir 扫描磁盘 masters/ 目录，加载每位大师的 master.json、mind.json 与可选 topics.json。
// 若提供 exists，则同步校验该大师专题引用的知识片段存在性。
func LoadMastersDir(dir string, catalog Catalog, exists func(masterID, passageID string) bool) (*MasterRegistry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取大师目录 %s: %w", dir, err)
	}
	var list []Master
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		subDir := filepath.Join(dir, entry.Name())
		metaPath := filepath.Join(subDir, "master.json")
		rawMeta, err := os.ReadFile(metaPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取大师元数据 %s: %w", metaPath, err)
		}
		var meta MasterMeta
		if err := json.Unmarshal(rawMeta, &meta); err != nil {
			return nil, fmt.Errorf("解析大师元数据 %s: %w", metaPath, err)
		}
		meta.ID = strings.TrimSpace(meta.ID)
		meta.Name = strings.TrimSpace(meta.Name)
		if meta.ID == "" || meta.Name == "" {
			return nil, fmt.Errorf("大师元数据 %s 缺少必填 id 或 name", metaPath)
		}

		mind := DefaultMind()
		mind.Identity.Name = meta.Name
		mindPath := filepath.Join(subDir, "mind.json")
		if rawMind, err := os.ReadFile(mindPath); err == nil {
			if err := json.Unmarshal(rawMind, &mind); err != nil {
				return nil, fmt.Errorf("解析大师思想总纲 %s: %w", mindPath, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("读取大师思想总纲 %s: %w", mindPath, err)
		}

		var topics []Topic
		topicsPath := filepath.Join(subDir, "topics.json")
		if rawTopics, err := os.ReadFile(topicsPath); err == nil {
			var tc TopicCatalog
			if err := json.Unmarshal(rawTopics, &tc); err != nil {
				return nil, fmt.Errorf("解析大师专题目录 %s: %w", topicsPath, err)
			}
			var checkFn func(string) bool
			if exists != nil {
				mid := meta.ID
				checkFn = func(pid string) bool { return exists(mid, pid) }
			}
			if err := ValidateTopics(tc.Topics, checkFn); err != nil {
				return nil, fmt.Errorf("校验大师 %s 专题目录: %w", meta.ID, err)
			}
			topics = tc.Topics
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("读取大师专题目录 %s: %w", topicsPath, err)
		}

		m := Master{
			ID:        meta.ID,
			Name:      meta.Name,
			Tagline:   strings.TrimSpace(meta.Tagline),
			Default:   meta.Default,
			SortOrder: meta.SortOrder,
			Mind:      mind,
			Topics:    topics,
		}
		if meta.ID == DefaultMasterID {
			m.Catalog = catalog
		}
		list = append(list, m)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("大师目录 %s 未发现有效的 master.json", dir)
	}
	return NewMasterRegistry(list...), nil
}

// SetPassageCounts 按大师 ID 写入启动期统计的片段数量，仅在启动装配阶段调用一次。
func (r *MasterRegistry) SetPassageCounts(counts map[string]int) {
	for id, m := range r.masters {
		m.PassageCount = counts[id]
		r.masters[id] = m
	}
}

// Get 按 ID 查找大师配置。
func (r *MasterRegistry) Get(id string) (Master, bool) {
	if r == nil {
		return Master{}, false
	}
	m, ok := r.masters[strings.TrimSpace(id)]
	return m, ok
}

// Default 返回默认大师配置。
func (r *MasterRegistry) Default() Master {
	if r == nil {
		return DefaultMaster()
	}
	return r.masters[r.defID]
}

// Resolve 按 ID 解析大师；传入空字符串或未知 ID 时安全回退到默认大师。
func (r *MasterRegistry) Resolve(id string) Master {
	if m, ok := r.Get(id); ok {
		return m
	}
	return r.Default()
}

// All 按配置排序返回全部已注册大师的副本列表。
func (r *MasterRegistry) All() []Master {
	if r == nil {
		return []Master{DefaultMaster()}
	}
	out := make([]Master, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.masters[id])
	}
	return out
}
