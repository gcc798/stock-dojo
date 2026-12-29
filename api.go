package main

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
)

var chatIDPattern = regexp.MustCompile(`^[a-zA-Z0-9-]{1,64}$`)

func historyRoutes(r *gin.Engine, db knowledge.HistoryStore) {
	r.GET("/api/history", func(c *gin.Context) {
		chats, err := db.History(c.Request.Context())
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, chats)
	})
	r.GET("/api/history/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !chatIDPattern.MatchString(id) {
			c.Status(http.StatusBadRequest)
			return
		}
		chat, err := db.GetChat(c.Request.Context(), id)
		if errors.Is(err, knowledge.ErrMissing) {
			c.Status(http.StatusNotFound)
			return
		}
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, chat)
	})
	r.PUT("/api/history", func(c *gin.Context) {
		var chat knowledge.Chat
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&chat) != nil || !chatIDPattern.MatchString(chat.ID) || len(chat.Turns) == 0 || len(chat.Turns) > 500 {
			c.Status(http.StatusBadRequest)
			return
		}
		for _, turn := range chat.Turns {
			if strings.TrimSpace(turn.Question) == "" || utf8.RuneCountInString(turn.Question) > maxQuestionRunes || turn.Answer.Title == "" {
				c.Status(http.StatusBadRequest)
				return
			}
		}
		if err := db.Save(c.Request.Context(), chat); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
	r.PATCH("/api/history/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !chatIDPattern.MatchString(id) {
			c.Status(http.StatusBadRequest)
			return
		}
		var req struct {
			Title string `json:"title"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" || utf8.RuneCountInString(title) > 60 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "会话标题需为 1 到 60 字"})
			return
		}
		err := db.Rename(c.Request.Context(), id, title)
		if errors.Is(err, knowledge.ErrMissing) {
			c.Status(http.StatusNotFound)
			return
		}
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, gin.H{"id": id, "title": title})
	})
	r.DELETE("/api/history/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !chatIDPattern.MatchString(id) {
			c.Status(http.StatusBadRequest)
			return
		}
		if err := db.Remove(c.Request.Context(), id); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
}

// memoryRoutes 提供透明可控的跨会话用户长期记忆查看、新增与删除接口。
func memoryRoutes(r *gin.Engine, db knowledge.MemoryStore) {
	if db == nil {
		return
	}
	r.GET("/api/memories", func(c *gin.Context) {
		items, err := db.ListMemories(c.Request.Context())
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, items)
	})
	r.POST("/api/memories", func(c *gin.Context) {
		var req struct {
			ID       string `json:"id"`
			Category string `json:"category"`
			Content  string `json:"content"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		if req.ID != "" && !chatIDPattern.MatchString(req.ID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的记忆标识"})
			return
		}
		saved, err := db.UpsertMemory(c.Request.Context(), knowledge.MemoryItem{
			ID:       req.ID,
			Category: req.Category,
			Content:  req.Content,
		})
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, saved)
	})
	r.DELETE("/api/memories/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !chatIDPattern.MatchString(id) {
			c.Status(http.StatusBadRequest)
			return
		}
		if err := db.DeleteMemory(c.Request.Context(), id); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.Status(http.StatusNoContent)
	})
}

func snapshotRoutes(r *gin.Engine, db knowledge.Repository, cards []knowledge.Card) {
	r.GET("/api/strategies", func(c *gin.Context) {
		list := []gin.H{}
		for _, card := range cards {
			if rules := knowledge.Rules(card.ID); len(rules) > 0 {
				list = append(list, gin.H{"id": card.ID, "name": card.Name, "rules": rules})
			}
		}
		c.JSON(http.StatusOK, list)
	})
	r.POST("/api/compare", func(c *gin.Context) {
		var snapshot knowledge.Snapshot
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&snapshot) != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		answer, err := knowledge.Compare(c.Request.Context(), db, snapshot, time.Now())
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请核对课程、事实和上海时点，不可填写未来时间。"})
			return
		}
		c.JSON(http.StatusOK, answer)
	})
}
