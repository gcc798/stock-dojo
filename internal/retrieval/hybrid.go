// Package retrieval 融合本机语义向量与全文关键词检索，并提供大模型流式推理、工具协议与离线兜底能力。
package retrieval

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"stock-dojo/internal/knowledge"
)

// Search 同一请求仅使用当前索引中存在的原段，编码不可用时返回关键词结果。
func Search(ctx context.Context, db knowledge.Repository, encoder *Encoder, q string) ([]knowledge.Source, string, error) {
	return SearchCourse(ctx, db, encoder, q, "")
}

// SearchCourse 融合全文和向量结果，传入课程 ID 时在融合前限制证据范围。
func SearchCourse(ctx context.Context, db knowledge.Repository, encoder *Encoder, q, course string) ([]knowledge.Source, string, error) {
	// 1：先取得关键词结果。点名但查不到的课程直接返回，避免向量结果引入其他课程。
	rows, err := db.SearchCourse(ctx, q, course)
	if err != nil {
		return nil, "", err
	}
	title, _ := knowledge.CourseReference(q)
	if course == "" && title != "" && len(rows) == 0 {
		return nil, "未找到题目指定的课程。", nil
	}
	var lexical []string
	for _, r := range rows {
		lexical = append(lexical, r.ID)
	}
	// 2：召回语义候选；编码失败时保留原有前三条关键词结果。
	if encoder == nil {
		return rows[:min(3, len(rows))], "语义检索暂不可用，已使用关键词检索。", ctx.Err()
	}
	dense, err := encoder.Query(ctx, knowledge.CourseSearchText(q))
	if err != nil {
		return rows[:min(3, len(rows))], "语义检索暂不可用，已使用关键词检索。", ctx.Err()
	}
	// 3：按课程范围过滤后融合，读取当前索引里的原段和邻段。
	if course == "" && title != "" {
		// 点名课程时，由匹配到的原稿选定版本，再让向量参与该课内的排序。
		course, _, _ = strings.Cut(lexical[0], ":")
	}
	if course != "" {
		outside := func(id string) bool { return !strings.HasPrefix(id, course+":") }
		dense = slices.DeleteFunc(dense, outside)
		lexical = slices.DeleteFunc(lexical, outside)
	}
	results, err := resolveCourseSources(ctx, db, Fuse(lexical, dense))
	if err != nil {
		return nil, "", err
	}
	return results, "本地混合检索（含相邻原段）", nil
}

// SearchDiverse 面向自然对话的跨来源混合检索；不限定大师时检索全部知识库。
func SearchDiverse(ctx context.Context, db knowledge.Repository, encoder *Encoder, q string) ([]knowledge.Source, string, error) {
	return SearchDiverseForMaster(ctx, db, encoder, "", q)
}

// SearchDiverseForMaster 按指定大师筛选跨来源证据；未指定大师且点名课程时进入单课程查询。
func SearchDiverseForMaster(ctx context.Context, db knowledge.Repository, encoder *Encoder, masterID, q string) ([]knowledge.Source, string, error) {
	masterID = strings.TrimSpace(masterID)
	if masterID == "" {
		if title, _ := knowledge.CourseReference(q); title != "" {
			return SearchCourse(ctx, db, encoder, q, "")
		}
	}
	// 1：保留全文原始顺序，排除可识别的其他大师片段。
	rows, err := searchLexicalForMaster(ctx, db, masterID, q)
	if err != nil {
		return nil, "", err
	}
	var lexical []string
	byID := make(map[string]knowledge.Source, len(rows))
	for _, r := range rows {
		if masterID != "" && r.MasterID != "" && r.MasterID != masterID {
			continue
		}
		lexical = append(lexical, r.ID)
		byID[r.ID] = r
	}
	// 2：语义召回成功时参与融合，编码器不可用时沿用关键词候选。
	queryText := truncateRunes(knowledge.CourseSearchText(q), 450)
	var dense []string
	hybrid := false
	if encoder != nil && queryText != "" {
		dense, err = encoder.Query(ctx, queryText)
		if err == nil {
			hybrid = true
		} else if ctx.Err() != nil {
			return nil, "", ctx.Err()
		} else {
			slog.Warn("向量检索降级为关键词检索", "error", err)
		}
	}
	ids := lexical
	notice := "语义检索暂不可用，已使用关键词检索。"
	if hybrid {
		ids = Fuse(lexical, dense)
		notice = "本地知识混合检索"
	}
	// 3：按已有候选顺序取证，筛选同课副本并补齐首段上下文。
	results, err := selectDiverseSources(ctx, db, masterID, ids, byID)
	if err != nil {
		return nil, "", err
	}
	return results, notice, nil
}
