package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"stock-dojo/internal/knowledge"
)

// Replace 在一个事务内替换知识片段和全文索引，失败时恢复上一版本。
func (s *Store) Replace(ctx context.Context, rows map[string]Passage) error {
	if len(rows) == 0 {
		return fmt.Errorf("拒绝空索引")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM search; DELETE FROM passage_metadata; DELETE FROM passages"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err = tx.ExecContext(ctx, "INSERT INTO passages VALUES(?,?,?,?,?)", r.ID, r.Title, r.Marker, r.Line, r.Text); err != nil {
			return err
		}
		tags, err := json.Marshal(r.Tags)
		if err != nil {
			return err
		}
		sourceType := cmp.Or(r.SourceType, "transcript")
		masterID := cmp.Or(strings.TrimSpace(r.MasterID), knowledge.DefaultMasterID)
		if _, err = tx.ExecContext(ctx, "INSERT INTO passage_metadata(id, clean, tags_json, disposition, canonical_id, source_type, master_id) VALUES(?,?,?,?,?,?,?)",
			r.ID, r.Clean, string(tags), r.Disposition, r.CanonicalID, sourceType, masterID); err != nil {
			return err
		}
		if r.Searchable {
			if _, err = tx.ExecContext(ctx, "INSERT INTO search VALUES(?,?,?)", r.ID, strings.Join(tokens(r.Title), " "), strings.Join(tokens(cmp.Or(r.Clean, r.Text)), " ")); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
