package jin10

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

type cachedQuery struct {
	data  json.RawMessage // 已校验的业务数据JSON
	until time.Time       // 按需缓存的有效期截止时间
}

// Query 匹配受支持的只读查询和允许的参数，防止未知工具被透传。
func (s *Service) Query(ctx context.Context, mode, input, cursor string) (json.RawMessage, error) {
	input = strings.TrimSpace(input)
	args := map[string]any{}
	switch mode {
	case "search_flash", "search_news":
		if input == "" || len([]rune(input)) > 80 {
			return nil, errors.New("请提供可用的财经关键词")
		}
		args["keyword"] = input
	case "get_news":
		if input == "" || len(input) > 40 {
			return nil, errors.New("请先通过资讯搜索取得文章 ID")
		}
		args["id"] = input
	case "get_quote", "get_kline":
		args["code"] = strings.ToUpper(input)
		if input == "" {
			return nil, errors.New("请提供报价品种代码")
		}
	case "list_flash", "list_news", "list_calendar":
	default:
		return nil, errors.New("未知的金十只读查询")
	}
	if cursor != "" {
		if !slices.Contains([]string{"list_flash", "list_news", "search_news"}, mode) {
			return nil, errors.New("该金十工具不接受分页游标")
		}
		args["cursor"] = cursor
	}
	key, err := json.Marshal([]any{mode, args})
	if err != nil {
		return nil, err
	}
	return s.query(ctx, string(key), mode, args)
}

// query 合并重复按需请求，避免多轮推理或并发页面消耗相同工具额度。
func (s *Service) query(ctx context.Context, key, mode string, args map[string]any) (json.RawMessage, error) {
	s.queryMu.Lock()
	cached := s.queryCache[key]
	s.queryMu.Unlock()
	if time.Now().Before(cached.until) {
		return cached.data, nil
	}
	result := s.queryTasks.DoChan(key, func() (any, error) {
		done, ok := s.onDemand.Begin()
		if !ok {
			return nil, context.Canceled
		}
		defer done()
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		defer cancel()
		data, err := s.client.call(opCtx, mode, args, false)
		if err != nil {
			return nil, err
		}
		ttl := 90 * time.Second
		if mode == "get_quote" {
			ttl = 15 * time.Second
		}
		now := time.Now()
		s.queryMu.Lock()
		if s.queryCache == nil {
			s.queryCache = make(map[string]cachedQuery)
		}
		for cachedKey, value := range s.queryCache {
			if !now.Before(value.until) {
				delete(s.queryCache, cachedKey)
			}
		}
		if len(s.queryCache) < 256 {
			s.queryCache[key] = cachedQuery{data: data, until: now.Add(ttl)}
		}
		s.queryMu.Unlock()
		return data, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case value := <-result:
		if value.Err != nil {
			return nil, value.Err
		}
		return value.Val.(json.RawMessage), nil
	}
}
