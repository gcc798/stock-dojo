package main

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
)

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
			ID       string `json:"id"`       // 对应记录的稳定标识
			Category string `json:"category"` // 记录所属的业务类别
			Content  string `json:"content"`  // 消息正文或业务内容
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
