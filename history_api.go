package main

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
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
			Title string `json:"title"` // 资讯、资料或对话的显示标题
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
