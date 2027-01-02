package api

import (
	"fmt"
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

func mountFrontend(r *gin.Engine, assets fs.FS) {
	if assets == nil {
		r.NoRoute(func(c *gin.Context) { c.JSON(http.StatusNotFound, gin.H{"error": "未找到资源"}) })
		return
	}
	static, err := fs.Sub(assets, "web/dist")
	if err != nil {
		panic(err)
	}
	index, err := fs.ReadFile(static, "index.html")
	if err != nil {
		panic(fmt.Errorf("读取首页: %w", err))
	}
	sub, err := fs.Sub(static, "assets")
	if err != nil {
		panic(err)
	}
	r.StaticFS("/assets", http.FS(sub))
	r.GET("/", func(c *gin.Context) { c.Data(http.StatusOK, "text/html; charset=utf-8", index) })
	r.NoRoute(func(c *gin.Context) { c.JSON(http.StatusNotFound, gin.H{"error": "未找到资源"}) })
}
