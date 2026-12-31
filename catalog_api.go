package main

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
)

type masterSummary struct {
	ID      string `json:"id"`      // 大师唯一标识
	Name    string `json:"name"`    // 大师显示名称
	Tagline string `json:"tagline"` // 流派一句话定位
	Default bool   `json:"default"` // 是否为默认大师
	Count   int    `json:"count"`   // 归属该大师的可检索知识片段数
}

type catalogCategory struct {
	Category string        `json:"category"` // 知识地图分组名称
	Items    []catalogItem `json:"items"`    // 该分组下的专题条目列表
}

type catalogItem struct {
	ID      string `json:"id"`      // 专题唯一标识
	Name    string `json:"name"`    // 专题显示名称
	Summary string `json:"summary"` // 专题核心逻辑摘要
}

func catalogRoutes(r *gin.Engine, deps serverDeps) {
	r.GET("/api/catalog", catalogHandler(deps))
}

func catalogHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		active := deps.Masters.Resolve(c.Query("master"))
		allMasters := deps.Masters.All()
		masterList := make([]masterSummary, 0, len(allMasters))
		for _, m := range allMasters {
			cnt := m.PassageCount
			if cnt == 0 && m.ID == deps.Masters.Default().ID {
				cnt = deps.Count
			}
			masterList = append(masterList, masterSummary{
				ID:      m.ID,
				Name:    m.Name,
				Tagline: m.Tagline,
				Default: m.Default,
				Count:   cnt,
			})
		}

		names := make([]string, 0, len(active.Topics)+len(active.Catalog.Cards))
		if len(active.Topics) > 0 {
			for _, topic := range active.Topics {
				names = append(names, topic.Name)
			}
		} else {
			for _, card := range active.Catalog.Cards {
				names = append(names, card.Name)
			}
		}
		activeCount := active.PassageCount
		if activeCount == 0 && active.ID == deps.Masters.Default().ID {
			activeCount = deps.Count
		}
		c.JSON(http.StatusOK, gin.H{
			"masters":       masterList,
			"active_master": active.ID,
			"master_name":   active.Name,
			"topics":        names,
			"categories":    groupTopics(active.Topics),
			"framework":     active.Mind.Framework,
			"count":         activeCount,
			"total_count":   deps.Count,
		})
	}
}

// groupTopics 保持专题定义顺序按分类聚合，供前端知识地图展示。
func groupTopics(topics []knowledge.Topic) []catalogCategory {
	var groups []catalogCategory
	indexByCat := map[string]int{}
	for _, topic := range topics {
		idx, ok := indexByCat[topic.Category]
		if !ok {
			idx = len(groups)
			indexByCat[topic.Category] = idx
			groups = append(groups, catalogCategory{Category: topic.Category})
		}
		groups[idx].Items = append(groups[idx].Items, catalogItem{
			ID:      topic.ID,
			Name:    topic.Name,
			Summary: topic.Summary,
		})
	}
	return groups
}
