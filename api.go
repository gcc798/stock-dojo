package main

import (
	"github.com/gin-gonic/gin"
	"gpjjv2/internal/lesson"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var chatID = regexp.MustCompile(`^[a-zA-Z0-9-]{1,64}$`)

func historyRoutes(r *gin.Engine, db lesson.HistoryStore) {
	r.GET("/api/history", func(c *gin.Context) {
		chats, err := db.History(c.Request.Context())
		if err != nil {
			c.Status(500)
			return
		}
		c.JSON(200, chats)
	})
	r.PUT("/api/history", func(c *gin.Context) {
		var chat lesson.Chat
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&chat) != nil || !chatID.MatchString(chat.ID) || len(chat.Turns) == 0 || len(chat.Turns) > 100 {
			c.Status(400)
			return
		}
		for _, turn := range chat.Turns {
			if strings.TrimSpace(turn.Question) == "" || len([]rune(turn.Question)) > 500 || turn.Answer.Title == "" {
				c.Status(400)
				return
			}
		}
		if err := db.Save(c.Request.Context(), chat); err != nil {
			c.Status(500)
			return
		}
		c.Status(204)
	})
	r.DELETE("/api/history/:id", func(c *gin.Context) {
		id := c.Param("id")
		if !chatID.MatchString(id) {
			c.Status(400)
			return
		}
		if err := db.Remove(c.Request.Context(), id); err != nil {
			c.Status(500)
			return
		}
		c.Status(204)
	})
}
func snapshotRoutes(r *gin.Engine, db lesson.Repository, cards []lesson.Card) {
	r.GET("/api/strategies", func(c *gin.Context) {
		list := []gin.H{}
		for _, card := range cards {
			if rules := lesson.Rules(card.ID); len(rules) > 0 {
				list = append(list, gin.H{"id": card.ID, "name": card.Name, "rules": rules})
			}
		}
		c.JSON(200, list)
	})
	r.POST("/api/compare", func(c *gin.Context) {
		var snapshot lesson.Snapshot
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&snapshot) != nil {
			c.Status(400)
			return
		}
		answer, err := lesson.Compare(c.Request.Context(), db, snapshot, time.Now())
		if err != nil {
			c.JSON(400, gin.H{"error": "请核对课程、事实和上海时点，不可填写未来时间。"})
			return
		}
		c.JSON(200, answer)
	})
}
