package main

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
)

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
