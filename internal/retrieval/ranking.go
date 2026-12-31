package retrieval

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"stock-dojo/internal/knowledge"
)

// Fuse 按倒数排名融合。前两条全文匹配各自保留在前二和前四的位置内。
func Fuse(lexical, dense []string) []string {
	scores := map[string]float64{}
	for _, list := range [][]string{lexical, dense} {
		for i, id := range list {
			scores[id] += 1 / float64(11+i)
		}
	}
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := ids[i], ids[j]
		if scores[a] == scores[b] {
			return a < b
		}
		return scores[a] > scores[b]
	})
	for rank, id := range lexical[:min(2, len(lexical))] {
		position := 1 + 2*rank
		if i := slices.Index(ids, id); i > position {
			copy(ids[position+1:i+1], ids[position:i])
			ids[position] = id
		}
	}
	return ids
}

// resolveCourseSources 读取单课程路径的前六个候选，并按原段位置补齐邻段。
func resolveCourseSources(ctx context.Context, db knowledge.Repository, ids []string) ([]knowledge.Source, error) {
	var results []knowledge.Source
	var selected []string
	for _, id := range ids {
		if len(results) == 6 {
			break
		}
		r, err := db.Lookup(ctx, id)
		if errors.Is(err, knowledge.ErrMissing) {
			continue
		}
		if err != nil {
			return nil, err
		}
		results = append(results, r)
		selected = append(selected, id)
	}
	// 补足首位原段的两个邻居。首位在课稿起点时向后取两段，避免漏掉紧接开场的定义。
	if len(results) > 0 {
		uid, number, _ := strings.Cut(results[0].ID, ":")
		n, err := strconv.Atoi(number)
		if err != nil {
			return nil, err
		}
		offsets := []int{-1, 1}
		if n == 0 {
			offsets = []int{1, 2}
		}
		for _, offset := range offsets {
			if n+offset < 0 {
				continue
			}
			key := uid + ":" + strconv.Itoa(n+offset)
			if slices.Contains(selected, key) {
				continue
			}
			row, err := db.Lookup(ctx, key)
			if errors.Is(err, knowledge.ErrMissing) {
				if n == 0 {
					break
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			results = append(results, row)
		}
	}
	return results, nil
}

var leadingDatePrefix = regexp.MustCompile(`^(?:\d{4}年)?\s*\d{1,2}月\d{1,2}日\s*`)

// normalizeCourseKey 去掉课名开头的日期前缀与空白，避免同课的不同日期副本占满跨课名额。
func normalizeCourseKey(title, courseID string) string {
	cleaned := strings.TrimSpace(leadingDatePrefix.ReplaceAllString(strings.TrimSpace(title), ""))
	if cleaned == "" {
		return courseID
	}
	return cleaned
}

// selectDiverseSources 按候选顺序取证，应用大师范围、跨课程去重和首段邻接补齐。
func selectDiverseSources(ctx context.Context, db knowledge.Repository, masterID string, ids []string, byID map[string]knowledge.Source) ([]knowledge.Source, error) {
	// maxTotal 混合检索返回的原段与邻段总上限
	const maxTotal = 8
	// maxPerCourse 邻段补齐前同一来源保留的证据上限
	const maxPerCourse = 2
	results := make([]knowledge.Source, 0, maxTotal)
	seenID := map[string]bool{}
	perCourse := map[string]int{}
	// 同一门资料若在全量库里同时存在带年份和无年份两个副本，仅保留排名最先出现的那个版本。
	chosenCourseByTitle := map[string]string{}
	// 1：按融合顺序跨多来源筛选原段，每份来源最多保留 2 段，并严格过滤至当前大师知识库。
	for _, id := range ids {
		if len(results) >= maxTotal-1 {
			break
		}
		if seenID[id] {
			continue
		}
		row, ok := byID[id]
		if !ok {
			var lookupErr error
			row, lookupErr = db.Lookup(ctx, id)
			if lookupErr != nil {
				if errors.Is(lookupErr, knowledge.ErrMissing) {
					continue
				}
				return nil, lookupErr
			}
		}
		if masterID != "" && row.MasterID != "" && row.MasterID != masterID {
			continue
		}
		courseID, _, _ := strings.Cut(row.ID, ":")
		key := normalizeCourseKey(row.Title, courseID)
		if chosen, exists := chosenCourseByTitle[key]; exists && chosen != courseID {
			continue
		}
		if perCourse[key] >= maxPerCourse {
			continue
		}
		chosenCourseByTitle[key] = courseID
		seenID[row.ID] = true
		perCourse[key]++
		results = append(results, row)
	}
	// 2：为排名第一的原段补入紧邻后一段，防止前提和结论恰好跨段切断。
	if len(results) > 0 && len(results) < maxTotal {
		uid, number, _ := strings.Cut(results[0].ID, ":")
		if n, err := strconv.Atoi(number); err == nil {
			for _, offset := range []int{1, -1} {
				if n+offset < 0 || len(results) >= maxTotal {
					continue
				}
				neighborID := uid + ":" + strconv.Itoa(n+offset)
				if seenID[neighborID] {
					continue
				}
				row, err := db.Lookup(ctx, neighborID)
				if errors.Is(err, knowledge.ErrMissing) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if masterID != "" && row.MasterID != "" && row.MasterID != masterID {
					continue
				}
				seenID[row.ID] = true
				results = append(results, row)
				break
			}
		}
	}
	return results, nil
}
