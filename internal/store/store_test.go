package store

import (
	"os"
	"path/filepath"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"testing"
)

func TestReplace(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := knowledge.Source{ID: "a:1", Title: "题材", Text: "观察板块梯队", MasterID: knowledge.DefaultMasterID, SourceType: "transcript"}
	p := Passage{Source: r, Searchable: true}
	for range 2 {
		if err = db.Replace(ctx, map[string]Passage{"a": p}); err != nil {
			t.Fatal(err)
		}
	}
	if db.Replace(ctx, map[string]Passage{"a": p, "b": p}) == nil {
		t.Fatal("重复键应回滚")
	}
	rows, err := db.Search(ctx, "板块梯队")
	if err != nil || len(rows) != 1 || rows[0] != r {
		t.Fatal(rows, err)
	}
	if err = db.Replace(ctx, map[string]Passage{"c": {ID: "b:1", Text: "观察板块梯队", Disposition: "相同正文"}}); err != nil {
		t.Fatal(err)
	}
	rows, err = db.Search(ctx, "板块梯队")
	if err != nil || len(rows) > 0 {
		t.Fatal(rows, err)
	}
	if archived, err := db.Lookup(ctx, "b:1"); err != nil || archived.Text != p.Text {
		t.Fatal("归档原段应可定位而不进入检索", archived, err)
	}
}

func TestHistoryIndependent(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	chat := knowledge.Chat{ID: "sample", Turns: []knowledge.Turn{{Question: "原始问题"}}}
	for _, q := range []string{"第一次", "第二次"} {
		chat.Turns[0].Question = q
		if err = db.Save(ctx, chat); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Replace(ctx, map[string]Passage{"a": {ID: "a:1", Text: "课程", Searchable: true}}); err != nil {
		t.Fatal(err)
	}
	history, err := db.History(ctx)
	if err != nil || len(history) != 1 || history[0].Turns[0].Question != "第二次" {
		t.Fatal(history, err)
	}
	if err = db.Remove(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}
	history, err = db.History(ctx)
	if err != nil || len(history) != 0 {
		t.Fatal(history, err)
	}
}

func TestAppendTurnRenameAndReuseSession(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1：连续追加两轮问答，验证顺序与自动标题。
	chat, err := db.AppendTurn(ctx, "session-1", knowledge.Turn{
		Question: "今天大盘缩量微跌怎么看？",
		Answer:   knowledge.Answer{Title: "指数预案", Message: "先当观察区"},
	})
	if err != nil || len(chat.Turns) != 1 || chat.Title == "" {
		t.Fatalf("首轮入库异常：%+v, %v", chat, err)
	}
	chat, err = db.AppendTurn(ctx, "session-1", knowledge.Turn{
		Question: "那手里后排票要不要先走？",
		Answer:   knowledge.Answer{Title: "题材分化", Message: "趁拉升先减或出局"},
	})
	if err != nil || len(chat.Turns) != 2 || chat.Turns[1].Question != "那手里后排票要不要先走？" {
		t.Fatalf("续聊追加异常：%+v, %v", chat, err)
	}

	// 2：重命名会话并在知识库重建后验证会话完整保留。
	if err := db.Rename(ctx, "session-1", "科技主线分化推演"); err != nil {
		t.Fatal(err)
	}
	if err := db.Replace(ctx, map[string]Passage{"a:0": {Source: knowledge.Source{ID: "a:0", Text: "课程"}, Searchable: true}}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := db.GetChat(ctx, "session-1")
	if err != nil || reloaded.Title != "科技主线分化推演" || len(reloaded.Turns) != 2 {
		t.Fatalf("重建索引后会话读取异常：%+v, %v", reloaded, err)
	}
}

func TestLoadExtraAndSourceTypePersistence(t *testing.T) {
	dir := t.TempDir()
	// 缺少目录时返回空映射而非错误。
	empty, err := LoadExtra(dir)
	if err != nil || len(empty) != 0 {
		t.Fatalf("空目录应返回 nil：%v %v", empty, err)
	}
	payload := `{"id":"ext_demo:0","title":"每日复盘笔记","marker":"review · 盘后总结","line":3,"text":"后排拉升看修复出局点","clean":"后排拉升看修复出局点","source_type":"review","tags":["复盘"],"searchable":true}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "passages.jsonl"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	extra, err := LoadExtra(dir)
	if err != nil || len(extra) != 1 || extra["ext_demo:0"].SourceType != "review" {
		t.Fatalf("加载扩展知识异常：%+v, %v", extra, err)
	}
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Replace(ctx, extra); err != nil {
		t.Fatal(err)
	}
	got, err := db.Lookup(ctx, "ext_demo:0")
	if err != nil || got.SourceType != "review" || got.Title != "每日复盘笔记" {
		t.Fatalf("读取多来源知识类型失败：%+v, %v", got, err)
	}
	hits, err := db.Search(ctx, "修复出局")
	if err != nil || len(hits) != 1 || hits[0].SourceType != "review" {
		t.Fatalf("全文检索多来源知识失败：%+v, %v", hits, err)
	}
}

func TestStockRegistryAndDailyCacheSurviveKnowledgeReplace(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := db.UpsertStock(ctx, market.StockInfo{
		Code:     "300059",
		Market:   "sz",
		Name:     "东方财富",
		Aliases:  []string{"东财"},
		Industry: "证券",
		Concepts: []string{"互联网金融", "券商概念"},
		Profile:  "互联网券商与金融信息龙头",
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDailyBars(ctx, "300059", []market.DailyBar{
		{TradeDate: "2026-12-26", Open: 17.8, Close: 17.95, High: 18.1, Low: 17.7, Amount: 1.2e9, PctChg: 0.84},
		{TradeDate: "2026-12-29", Open: 17.93, Close: 17.94, High: 18.01, Low: 17.82, Amount: 1.08e9, PctChg: -0.06},
	}); err != nil {
		t.Fatal(err)
	}
	// 知识库索引重建不应影响本地股票码表和历史收盘日 K 缓存。
	if err := db.Replace(ctx, map[string]Passage{"a:0": {Source: knowledge.Source{ID: "a:0", Text: "知识"}, Searchable: true}}); err != nil {
		t.Fatal(err)
	}
	found, err := db.FindStockByNameOrAlias(ctx, "东财")
	if err != nil || found.Code != "300059" || found.Industry != "证券" {
		t.Fatalf("按别名读取本地码表失败：%+v, %v", found, err)
	}
	bars, err := db.GetRecentBars(ctx, "300059", 10)
	if err != nil || len(bars) != 2 || bars[1].TradeDate != "2026-12-29" {
		t.Fatalf("读取历史日 K 缓存失败：%+v, %v", bars, err)
	}
}

func TestSearchCourseReference(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	passages := map[string]Passage{
		"earlier":  {ID: "a:0", Title: "1月1日 样本甲", Text: "复盘记录关键信息", Searchable: true},
		"later":    {ID: "b:0", Title: "1月2日 样本甲", Text: "复盘记录关键信息", Searchable: true},
		"other":    {ID: "c:0", Title: "1月2日 样本乙", Text: "复盘记录关键信息", Searchable: true},
		"compound": {ID: "0:0", Title: "2026年1月2日 样本甲+其他主题", Text: "复盘记录复盘记录复盘记录", Searchable: true},
	}
	if err := db.Replace(ctx, passages); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Search(ctx, "1月2日那篇《样本甲》如何记录复盘？")
	if err != nil || len(rows) != 2 || rows[0].ID != "b:0" || rows[1].ID != "0:0" {
		t.Fatalf("应在指定日期和课程中检索，得到 %v，错误 %v", rows, err)
	}
	rows, err = db.SearchCourse(ctx, "怎样记录复盘？", "b")
	if err != nil || len(rows) != 1 || rows[0].ID != "b:0" {
		t.Fatalf("按课程补取正文时混入其他课程：%v，错误 %v", rows, err)
	}
	rows, err = db.Search(ctx, "1月2日那篇《样本甲》呢？")
	if err != nil || len(rows) < 1 || rows[0].ID != "b:0" {
		t.Fatalf("问题正文无关键词时丢失了点名课程：%v，错误 %v", rows, err)
	}
}

func TestSessionSummaryOptimisticLockAndUserMemories(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1：创建会话并验证乐观锁摘要更新（旧版本号不匹配时拒绝覆盖）。
	if _, err := db.AppendTurn(ctx, "chat-sum-1", knowledge.Turn{
		Question: "300059 怎么看？",
		Answer:   knowledge.Answer{Title: "东方财富", Message: "先看大盘和证券板块。"},
	}); err != nil {
		t.Fatal(err)
	}
	ok, err := db.UpdateSessionSummary(ctx, "chat-sum-1", 0, 4, "已讨论 300059，偏短线")
	if err != nil || !ok {
		t.Fatalf("首次乐观锁更新摘要失败：ok=%t err=%v", ok, err)
	}
	staleOK, err := db.UpdateSessionSummary(ctx, "chat-sum-1", 0, 5, "过时并发覆盖")
	if err != nil || staleOK {
		t.Fatalf("过时期望轮次不应覆盖已有摘要：staleOK=%t err=%v", staleOK, err)
	}
	chat, err := db.GetChat(ctx, "chat-sum-1")
	if err != nil || chat.Summary != "已讨论 300059，偏短线" || chat.SummaryUntilTurn != 4 {
		t.Fatalf("读取持久化摘要不符：%+v err=%v", chat, err)
	}

	// 2：验证跨会话长期记忆增删查与索引重建隔离。
	saved, err := db.UpsertMemory(ctx, knowledge.MemoryItem{Category: "style", Content: "上班族，偏短线低吸与波段"})
	if err != nil || saved.ID == "" || saved.Category != "style" {
		t.Fatalf("保存长期记忆失败：%+v err=%v", saved, err)
	}
	if err := db.Replace(ctx, map[string]Passage{"p:0": {Source: knowledge.Source{ID: "p:0", Text: "知识"}, Searchable: true}}); err != nil {
		t.Fatal(err)
	}
	list, err := db.ListMemories(ctx)
	if err != nil || len(list) != 1 || list[0].Content != "上班族，偏短线低吸与波段" {
		t.Fatalf("读取长期记忆失败：%+v err=%v", list, err)
	}
	if err := db.DeleteMemory(ctx, saved.ID); err != nil {
		t.Fatal(err)
	}
	after, err := db.ListMemories(ctx)
	if err != nil || len(after) != 0 {
		t.Fatalf("删除长期记忆后列表应为空：%+v err=%v", after, err)
	}
}

func TestMultiMasterPassageAndSessionIsolation(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1：写入归属两位不同大师的知识片段，验证检索按 master_id 严格隔离。
	passages := map[string]Passage{
		"m1:0": {
			Source:     knowledge.Source{ID: "m1:0", Title: "短线龙头心法", Text: "龙头涨停分歧转一致时接力打板", MasterID: "laiquyouxin", SourceType: "transcript"},
			Searchable: true,
		},
		"m2:0": {
			Source:     knowledge.Source{ID: "m2:0", Title: "中线趋势守则", Text: "远离涨停连板情绪票，只在均线回踩低吸", MasterID: "trend_master", SourceType: "article"},
			Searchable: true,
		},
	}
	if err := db.Replace(ctx, passages); err != nil {
		t.Fatal(err)
	}
	hits1, err := db.SearchForMaster(ctx, "laiquyouxin", "涨停")
	if err != nil || len(hits1) != 1 || hits1[0].MasterID != "laiquyouxin" {
		t.Fatalf("大师 A 检索发生跨大师串味：%+v err=%v", hits1, err)
	}
	hits2, err := db.SearchForMaster(ctx, "trend_master", "涨停")
	if err != nil || len(hits2) != 1 || hits2[0].MasterID != "trend_master" {
		t.Fatalf("大师 B 检索发生跨大师串味：%+v err=%v", hits2, err)
	}

	// 2：验证会话按 master_id 绑定落库，互不混淆。
	c1, err := db.AppendTurnForMaster(ctx, "chat-m1", "laiquyouxin", knowledge.Turn{Question: "问A", Answer: knowledge.Answer{Title: "来去由心", Message: "答A"}})
	if err != nil || c1.MasterID != "laiquyouxin" {
		t.Fatalf("大师 A 会话绑定失败：%+v err=%v", c1, err)
	}
	c2, err := db.AppendTurnForMaster(ctx, "chat-m2", "trend_master", knowledge.Turn{Question: "问B", Answer: knowledge.Answer{Title: "趋势大师", Message: "答B"}})
	if err != nil || c2.MasterID != "trend_master" {
		t.Fatalf("大师 B 会话绑定失败：%+v err=%v", c2, err)
	}
}

func TestStockBoundRadarChatSessionAndRuleTitle(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1：验证看板触发的会话自动按“股票简称/代码-实战”规则命名并持久化标的关联。
	c1, err := db.AppendTurnWithMeta(ctx, "chat-stock-1", "laiquyouxin", knowledge.ChatMeta{
		StockCode:   "000521",
		StockName:   "长虹美菱",
		SourceScene: "radar",
	}, knowledge.Turn{
		Question: "按你的体系帮我深拆一下长虹美菱当前这份盘面",
		Answer:   knowledge.Answer{Title: "来去由心", Message: "首轮分析"},
	})
	if err != nil {
		t.Fatalf("创建关联股票会话失败: %v", err)
	}
	if c1.Title != "长虹美菱/000521-实战" || c1.StockCode != "000521" || c1.StockName != "长虹美菱" || c1.SourceScene != "radar" {
		t.Fatalf("规则标题或标的关联未生效: %+v", c1)
	}

	// 2：同一会话继续追问时保留原有标题与关联字段，不新建重复会话。
	c2, err := db.AppendTurnWithMeta(ctx, "chat-stock-1", "laiquyouxin", knowledge.ChatMeta{}, knowledge.Turn{
		Question: "午后放量拉升怎么看？",
		Answer:   knowledge.Answer{Title: "来去由心", Message: "第二轮跟进"},
	})
	if err != nil || len(c2.Turns) != 2 || c2.Title != "长虹美菱/000521-实战" || c2.StockCode != "000521" {
		t.Fatalf("复用同股会话追问后元数据丢失: %+v err=%v", c2, err)
	}

	list, err := db.History(ctx)
	if err != nil || len(list) != 1 || list[0].StockCode != "000521" {
		t.Fatalf("History 读取关联股票元数据异常: %+v err=%v", list, err)
	}
}
