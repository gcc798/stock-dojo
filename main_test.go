package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"stock-dojo/internal/agent"
	"stock-dojo/internal/api"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
	"strings"
	"sync"
	"testing"
)

func TestPilot(t *testing.T) {
	if _, err := os.Stat("data/corpus-audit/v1/sample.jsonl"); os.IsNotExist(err) {
		t.Skip("需要本地审计样本")
	}
	var catalog knowledge.Catalog
	var review struct {
		Variants map[string]string // 主资料名称与已登记变体的映射
	}
	var questions []struct {
		ID, Question string     // 对应记录的稳定标识，样本预设的问题
		Evidence     [][]string // 样本对应的正确证据集合
	}
	for path, out := range map[string]any{"knowledge/cards.json": &catalog, "knowledge/review.json": &review, "evaluation/datasets/pilot-v1/questions.json": &questions} {
		if err := config(path, out); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.Load("data/corpus-audit/v1", catalog, review.Variants)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Replace(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	encoder := &retrieval.Encoder{DataDir: "data/corpus-audit/v1"}
	defer encoder.Close()
	tools := agent.NewToolRegistry()
	agent.RegisterDefaultTools(tools, agent.ToolDeps{Repo: db, Registry: db, Encoder: encoder, Catalog: catalog, Mind: knowledge.DefaultMind()})
	handler := api.NewRouter(api.Deps{FrontendFS: assets,
		Store:   db,
		Catalog: catalog,
		Mind:    knowledge.DefaultMind(),
		Count:   len(rows),
		Encoder: encoder,
		Tools:   tools,
		Skills:  agent.DefaultSkills(false),
	})
	for _, q := range questions {
		t.Run(q.ID, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"question": q.Question})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/ask", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			var a knowledge.Answer
			if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &a) != nil {
				t.Fatal(res.Code)
			}
			if len(q.Evidence) == 0 && (len(a.Sources) > 0 || a.Title != "资料不足") {
				t.Fatal("误答边界题")
			}
			for _, group := range q.Evidence {
				if !slices.ContainsFunc(a.Sources, func(r knowledge.Source) bool { return slices.Contains(group, r.ID) }) {
					t.Errorf("缺少证据 %v", group)
				}
			}
		})
	}
}

func TestFullCorpus(t *testing.T) {
	// dir 测试使用的语料目录
	const dir = "data/corpus-audit/full-v1"
	if _, err := os.Stat(dir + "/corpus.jsonl"); os.IsNotExist(err) {
		t.Skip("需要本机全量语料")
	}
	var catalog knowledge.Catalog
	var report struct {
		Segments int // 发布侧记录的原文拆分片段
	}
	if err := config("knowledge/cards.json", &catalog); err != nil {
		t.Fatal(err)
	}
	if err := config(dir+"/report.json", &report); err != nil {
		t.Fatal(err)
	}
	passages, err := store.Load(dir, catalog, nil)
	if err != nil || len(passages) != report.Segments {
		t.Fatalf("全量加载 %d/%d 段，错误 %v", len(passages), report.Segments, err)
	}
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Replace(t.Context(), passages); err != nil {
		t.Fatal(err)
	}
	for id, passage := range passages {
		if passage.Searchable {
			continue
		}
		source, err := db.Lookup(t.Context(), id)
		if err != nil || source.Text != passage.Text || len(passage.Tags) == 0 {
			t.Fatalf("归档原段 %s 的来源或标签丢失: %v", id, err)
		}
	}
	mind, topics, err := loadMindAndTopics(passages, true)
	if err != nil || mind.Identity.Name == "" || len(topics) == 0 {
		t.Fatalf("全量思想总纲或专题校验失败：mind=%+v topics=%d err=%v", mind.Identity, len(topics), err)
	}
}

func TestCatalogAndStreamFallback(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Replace(t.Context(), map[string]store.Passage{
		"c1:0": {Source: knowledge.Source{ID: "c1:0", Title: "竞价三一战法", Text: "竞价三一不是三项都第一"}, Searchable: true},
	}); err != nil {
		t.Fatal(err)
	}
	topics := []knowledge.Topic{{
		ID: "auction", Name: "竞价三一与隔夜封单", Category: "竞价与盘口",
		Keywords: []string{"竞价三一"}, Summary: "先限定范围再综合看三项。",
		Rules: []string{"不是三项全第一"}, Passages: []string{"c1:0"},
	}}
	tools := agent.NewToolRegistry()
	agent.RegisterDefaultTools(tools, agent.ToolDeps{Repo: db, Registry: db, Mind: knowledge.DefaultMind(), Topics: topics})
	handler := api.NewRouter(api.Deps{FrontendFS: assets,
		Store:     db,
		Mind:      knowledge.DefaultMind(),
		Topics:    topics,
		Count:     1,
		Inference: llm.Inference{Provider: "deepseek"},
		Tools:     tools,
		Skills:    agent.DefaultSkills(false),
	})

	// 1：验证知识地图目录接口返回分类与专题列表。
	catRes := httptest.NewRecorder()
	handler.ServeHTTP(catRes, httptest.NewRequest("GET", "/api/catalog", nil))
	if catRes.Code != 200 || !strings.Contains(catRes.Body.String(), "竞价三一与隔夜封单") {
		t.Fatalf("目录接口返回异常：%d %s", catRes.Code, catRes.Body.String())
	}

	// 2：传入 chat_id 时流式接口应走优雅降级、自动持久化会话并支持重命名与复查。
	body := `{"chat_id":"persist-demo-1","question":"竞价三一是不是三项都第一？"}`
	req := httptest.NewRequest("POST", "/api/chat/stream", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	streamRes := httptest.NewRecorder()
	handler.ServeHTTP(streamRes, req)
	out := streamRes.Body.String()
	if streamRes.Code != 200 || !strings.Contains(out, "event: meta") || !strings.Contains(out, "event: done") || !strings.Contains(out, `"persisted":true`) {
		t.Fatalf("流式接口未正常持久化并返回 meta/done：%d\n%s", streamRes.Code, out)
	}

	// 3：验证可从数据库直接读取该会话，并支持重命名与继续追问复用。
	getRes := httptest.NewRecorder()
	handler.ServeHTTP(getRes, httptest.NewRequest("GET", "/api/history/persist-demo-1", nil))
	if getRes.Code != 200 || !strings.Contains(getRes.Body.String(), "竞价三一是不是三项都第一") {
		t.Fatalf("持久化会话读取失败：%d %s", getRes.Code, getRes.Body.String())
	}
	renameReq := httptest.NewRequest("PATCH", "/api/history/persist-demo-1", strings.NewReader(`{"title":"竞价三一学习"}`))
	renameReq.Header.Set("Content-Type", "application/json")
	renameRes := httptest.NewRecorder()
	handler.ServeHTTP(renameRes, renameReq)
	if renameRes.Code != 200 || !strings.Contains(renameRes.Body.String(), "竞价三一学习") {
		t.Fatalf("会话重命名失败：%d %s", renameRes.Code, renameRes.Body.String())
	}
	secondReq := httptest.NewRequest("POST", "/api/chat/stream", strings.NewReader(`{"chat_id":"persist-demo-1","question":"弱势环境呢？"}`))
	secondReq.Header.Set("Content-Type", "application/json")
	secondRes := httptest.NewRecorder()
	handler.ServeHTTP(secondRes, secondReq)
	saved, err := db.GetChat(t.Context(), "persist-demo-1")
	if err != nil || saved.Title != "竞价三一学习" || len(saved.Turns) != 2 {
		t.Fatalf("续聊后会话轮次或标题未保留：%+v, %v", saved, err)
	}
}

func TestConsoleHandlerFormat(t *testing.T) {
	var buf bytes.Buffer
	handler := &consoleHandler{out: &buf, level: slog.LevelInfo, mu: &sync.Mutex{}}
	logger := slog.New(handler).With("req_id", "r-0001")
	logger.Debug("不应输出")
	_, file, line, _ := runtime.Caller(0)
	logger.Info("收到提问", "mode", "stream", "question", "宁王 今天", "empty", "")
	logger.Warn("行情降级", "code", "300750")
	logger.Error("对话失败", "error", "timeout")
	out := buf.String()
	want := fmt.Sprintf(`[info] [r-0001] %s:%d 收到提问 | mode=stream question="宁王 今天"`, file, line+1)
	if !strings.Contains(out, want) || !strings.Contains(out, "[warn] [r-0001]") || !strings.Contains(out, "[error] [r-0001]") || strings.Contains(out, "empty=") || strings.Count(out, "\n") != 3 {
		t.Fatalf("日志格式或过滤异常：\n%s", out)
	}
	t.Log(out)
	buf.Reset()
	if err := handler.Handle(t.Context(), slog.Record{Level: slog.LevelDebug, Message: "无调用位置"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(buf.String(), "[debug] 无调用位置\n") {
		t.Fatal(buf.String())
	}
}

func TestStandardLogSource(t *testing.T) {
	old, flags, writer := slog.Default(), log.Flags(), log.Writer()
	t.Cleanup(func() {
		slog.SetDefault(old)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	t.Setenv("LOG_LEVEL", "info")
	setupLogger()
	var buf bytes.Buffer
	slog.Default().Handler().(*consoleHandler).out = &buf
	_, file, line, _ := runtime.Caller(0)
	log.Print("goose: no migrations to run")
	if !strings.Contains(buf.String(), fmt.Sprintf("[info] %s:%d goose:", file, line+1)) {
		t.Fatal(buf.String())
	}
}

func TestDiskSkillsAndMemoryRoutes(t *testing.T) {
	// 1：验证项目根目录 skills/*/SKILL.md 可被第 1 层元数据加载并在命中时按需读取正文。
	skills, err := agent.LoadSkillsDir("skills", true)
	if err != nil {
		t.Fatalf("加载磁盘 skills 目录失败：%v", err)
	}
	if len(skills.All()) != 4 {
		t.Fatalf("期望加载 4 个磁盘技能，实际 %d", len(skills.All()))
	}
	matched, tools := skills.Match("帮我看看 300059 今天为什么跌？", nil)
	if len(matched) != 3 || !slices.Contains(tools, "fetch_stock_snapshot") {
		t.Fatalf("磁盘技能按需路由异常：matched=%d tools=%v", len(matched), tools)
	}
	_, externalTools := skills.Match("美联储的最新快讯", nil)
	if !slices.Contains(externalTools, "get_external_market") {
		t.Fatalf("财经事件未匹配金十查询工具: %v", externalTools)
	}

	for _, s := range matched {
		resolved, err := skills.Resolve(s)
		if err != nil || strings.TrimSpace(resolved.Instructions) == "" {
			t.Fatalf("磁盘技能 %s 按需加载正文失败：%v", s.ID, err)
		}
	}

	// 2：验证 /api/memories 的增、查、删接口。
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := api.NewRouter(api.Deps{FrontendFS: assets, Store: db, Mind: knowledge.DefaultMind(), Skills: skills, Tools: agent.NewToolRegistry()})

	postReq := httptest.NewRequest("POST", "/api/memories", strings.NewReader(`{"category":"style","content":"偏短线低吸，午盘后看盘"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRes := httptest.NewRecorder()
	handler.ServeHTTP(postRes, postReq)
	if postRes.Code != 200 {
		t.Fatalf("新增长期记忆失败：%d %s", postRes.Code, postRes.Body.String())
	}
	var saved knowledge.MemoryItem
	if err := json.Unmarshal(postRes.Body.Bytes(), &saved); err != nil || saved.ID == "" {
		t.Fatalf("解析新增长期记忆失败：%v %s", err, postRes.Body.String())
	}

	getRes := httptest.NewRecorder()
	handler.ServeHTTP(getRes, httptest.NewRequest("GET", "/api/memories", nil))
	if getRes.Code != 200 || !strings.Contains(getRes.Body.String(), "偏短线低吸") {
		t.Fatalf("读取长期记忆列表失败：%d %s", getRes.Code, getRes.Body.String())
	}

	delRes := httptest.NewRecorder()
	handler.ServeHTTP(delRes, httptest.NewRequest("DELETE", "/api/memories/"+saved.ID, nil))
	if delRes.Code != 204 {
		t.Fatalf("删除长期记忆失败：%d", delRes.Code)
	}

	// 3：验证磁盘 masters/ 目录加载及 /api/catalog 返回多大师列表。
	masters, err := knowledge.LoadMastersDir("masters", knowledge.Catalog{}, nil)
	if err != nil || len(masters.All()) == 0 {
		t.Fatalf("加载磁盘 masters/ 目录失败：%v", err)
	}
	catHandler := api.NewRouter(api.Deps{FrontendFS: assets, Store: db, Masters: masters, Skills: skills, Tools: agent.NewToolRegistry()})
	catRes := httptest.NewRecorder()
	catHandler.ServeHTTP(catRes, httptest.NewRequest("GET", "/api/catalog?master=laiquyouxin", nil))
	if catRes.Code != 200 || !strings.Contains(catRes.Body.String(), `"active_master":"laiquyouxin"`) || !strings.Contains(catRes.Body.String(), `"masters":[`) {
		t.Fatalf("多大师目录接口返回异常：%d %s", catRes.Code, catRes.Body.String())
	}

	// 4：验证冷启动场景（无本地 corpus-audit 语料时）可从 masters/ 生成内置种子片段并支持 FTS5 检索。
	seedRows := seedPassagesFromMasters(masters)
	if len(seedRows) == 0 {
		t.Fatal("冷启动内置种子知识片段不应为空")
	}
	if err := db.Replace(t.Context(), seedRows); err != nil {
		t.Fatalf("写入冷启动种子索引失败：%v", err)
	}
	hits, err := db.SearchForMaster(t.Context(), "laiquyouxin", "竞价三一")
	if err != nil || len(hits) == 0 {
		t.Fatalf("冷启动种子知识库应可检索竞价三一：hits=%+v err=%v", hits, err)
	}
}
