// Package retrieval 融合本机语义向量与全文关键词检索，并提供大模型流式推理、工具协议与离线兜底能力。
package retrieval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/knowledge"
)

// Encoder 串行复用一个离线编码器，超时或协议错误后重新启动。
type Encoder struct {
	DataDir string         // 语料与向量发布目录路径
	mu      sync.Mutex     // 串行化访问子进程的互斥锁
	cmd     *exec.Cmd      // 后台运行的 Python Jina 编码子进程
	input   io.WriteCloser // 向子进程发送查询词的标准输入管道
	output  *json.Decoder  // 读取子进程返回候选 ID 列表的标准输出解码器
}

func (e *Encoder) start() error {
	python := os.Getenv("GPJJ_PYTHON")
	if python == "" {
		python = ".agents.work/tasks/model-eval/venv/bin/python"
	}
	cmd := exec.Command(python, "-B", "evaluation/semantic.py", "serve")
	if e.DataDir != "" {
		cmd.Args = append(cmd.Args, "--data", e.DataDir)
	}
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		out.Close()
		return err
	}
	e.cmd = cmd
	e.input = input
	e.output = json.NewDecoder(out)
	return nil
}
func (e *Encoder) stop() {
	if e.cmd != nil {
		e.input.Close()
		_ = e.cmd.Process.Kill()
		_ = e.cmd.Wait()
		e.cmd = nil
	}
}

// Close 终止编码器并回收子进程。
func (e *Encoder) Close() { e.mu.Lock(); defer e.mu.Unlock(); e.stop() }

// Query 在单次超时预算内返回前 30 个语义匹配。并发占用时调用方回退全文检索。
func (e *Encoder) Query(ctx context.Context, q string) ([]string, error) {
	if !e.mu.TryLock() {
		return nil, fmt.Errorf("编码器忙")
	}
	defer e.mu.Unlock()
	if e.cmd == nil {
		if err := e.start(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	proc := e.cmd.Process
	stop := context.AfterFunc(ctx, func() { _ = proc.Kill() })
	var ids []string
	err := json.NewEncoder(e.input).Encode(q)
	if err == nil {
		err = e.output.Decode(&ids)
	}
	if !stop() || err != nil || len(ids) == 0 || len(ids) > 30 {
		e.stop()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("向量查询失败 %v", err)
	}
	return ids, nil
}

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

// Search 同一请求仅使用当前索引中存在的原段，编码不可用时返回关键词结果。
func Search(ctx context.Context, db knowledge.Repository, encoder *Encoder, q string) ([]knowledge.Source, string, error) {
	return SearchCourse(ctx, db, encoder, q, "")
}

// SearchCourse 融合全文和向量结果，传入课程 ID 时在融合前限制证据范围。
func SearchCourse(ctx context.Context, db knowledge.Repository, encoder *Encoder, q, course string) ([]knowledge.Source, string, error) {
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
	dense, err := encoder.Query(ctx, knowledge.CourseSearchText(q))
	if err != nil {
		return rows[:min(3, len(rows))], "语义检索暂不可用，已使用关键词检索。", ctx.Err()
	}
	if course == "" && title != "" {
		// 点名课程时，由匹配到的原稿选定版本，再让向量参与该课内的排序。
		course, _, _ = strings.Cut(lexical[0], ":")
	}
	if course != "" {
		outside := func(id string) bool { return !strings.HasPrefix(id, course+":") }
		dense = slices.DeleteFunc(dense, outside)
		lexical = slices.DeleteFunc(lexical, outside)
	}
	ids := Fuse(lexical, dense)
	var results []knowledge.Source
	for _, id := range ids[:min(len(ids), 6)] {
		r, err := db.Lookup(ctx, id)
		if err != nil {
			return nil, "", err
		}
		results = append(results, r)
	}
	// 补足首位原段的两个邻居。首位在课稿起点时向后取两段，避免漏掉紧接开场的定义。
	if len(results) > 0 {
		uid, number, _ := strings.Cut(results[0].ID, ":")
		n, err := strconv.Atoi(number)
		if err != nil {
			return nil, "", err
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
			if slices.Contains(ids[:min(len(ids), 6)], key) {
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
				return nil, "", err
			}
			results = append(results, row)
		}
	}
	return results, "本地混合检索（含相邻原段）", nil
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

// SearchDiverse 面向自然对话的跨来源混合检索；不限定大师时检索全部知识库。
func SearchDiverse(ctx context.Context, db knowledge.Repository, encoder *Encoder, q string) ([]knowledge.Source, string, error) {
	return SearchDiverseForMaster(ctx, db, encoder, "", q)
}

// SearchDiverseForMaster 仅在指定大师的知识库内执行跨来源混合检索（点名具体资料时锁单来源，其余情况跨多来源取证并去重）。
func SearchDiverseForMaster(ctx context.Context, db knowledge.Repository, encoder *Encoder, masterID, q string) ([]knowledge.Source, string, error) {
	masterID = strings.TrimSpace(masterID)
	if masterID == "" {
		if title, _ := knowledge.CourseReference(q); title != "" {
			return SearchCourse(ctx, db, encoder, q, "")
		}
	}
	var rows []knowledge.Source
	var err error
	if mr, ok := db.(knowledge.MasterRepository); ok && masterID != "" {
		rows, err = mr.SearchForMaster(ctx, masterID, q)
	} else {
		rows, err = db.Search(ctx, q)
	}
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
	const maxTotal = 8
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
				return nil, "", lookupErr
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
					return nil, "", err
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
	return results, notice, nil
}
