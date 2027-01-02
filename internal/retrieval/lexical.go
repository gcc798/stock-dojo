package retrieval

import (
	"context"
	"strings"

	"stock-dojo/internal/knowledge"
)

// searchLexicalForMaster 优先使用存储提供的按大师全文查询。旧存储由后续阶段过滤可识别的跨大师证据。
func searchLexicalForMaster(ctx context.Context, db knowledge.Repository, masterID, q string) ([]knowledge.Source, error) {
	if mr, ok := db.(knowledge.MasterRepository); ok && masterID != "" {
		return mr.SearchForMaster(ctx, masterID, q)
	}
	return db.Search(ctx, q)
}

func truncateRunes(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}
