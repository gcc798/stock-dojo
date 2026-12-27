package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"gpjjv2/internal/lesson"
	"gpjjv2/internal/retrieval"
	"gpjjv2/internal/store"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed web/dist
var assets embed.FS

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
func config(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// run 在启动监听前完成原稿核对和原子建库，退出时等待请求结束。
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	inference, err := inferenceConfig(".env")
	if err != nil {
		return err
	}
	var catalog struct{ Cards []lesson.Card }
	var review struct{ Variants map[string]string }
	if err := config("knowledge/cards.json", &catalog); err != nil {
		return err
	}
	if err := config("knowledge/review.json", &review); err != nil {
		return err
	}
	rows, err := store.Load("data/corpus-audit/v1", catalog.Cards, review.Variants)
	if err != nil {
		return err
	}
	file, err := os.OpenFile("data/knowledge.sqlite3", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = file.Chmod(0600); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	db, err := store.Open(ctx, "data/knowledge.sqlite3")
	if err != nil {
		return err
	}
	defer db.Close()
	if err = db.Replace(ctx, rows); err != nil {
		return err
	}
	encoder := &retrieval.Encoder{}
	defer encoder.Close()
	server := http.Server{Addr: "127.0.0.1:8787", Handler: router(db, catalog.Cards, len(rows), encoder, inference), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 125 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	log.Printf("http://%s · %d 段", server.Addr, len(rows))
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		timeout, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err = server.Shutdown(timeout); err != nil {
			return err
		}
		if err = <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
func router(db interface {
	lesson.Repository
	lesson.HistoryStore
}, cards []lesson.Card, count int, encoder *retrieval.Encoder, inference retrieval.Inference) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		if c.Request.Header.Get("Sec-Fetch-Site") == "cross-site" {
			c.AbortWithStatus(403)
			return
		}
		if origin := c.Request.Header.Get("Origin"); origin != "" && origin != "http://"+c.Request.Host {
			c.AbortWithStatus(403)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		c.Next()
	})
	historyRoutes(r, db)
	snapshotRoutes(r, db, cards)
	r.GET("/favicon.ico", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	r.GET("/api/catalog", func(c *gin.Context) {
		topics := []string{}
		for _, card := range cards {
			topics = append(topics, card.Name)
		}
		c.JSON(200, gin.H{"topics": topics, "count": count})
	})
	r.POST("/api/ask", func(c *gin.Context) {
		var req struct{ Question, Previous, Mode string }
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Question) == "" || utf8.RuneCountInString(req.Question) > 500 {
			c.JSON(400, gin.H{"error": "请输入 1 到 500 字的问题"})
			return
		}
		ctx := c.Request.Context()
		if req.Mode != "" && req.Mode != "study" && req.Mode != "extract" && req.Mode != "search" {
			c.Status(400)
			return
		}
		card := lesson.Match(cards, req.Question, req.Previous)
		if req.Mode == "study" {
			if lesson.StudyOverview(req.Question) {
				var names []string
				for _, item := range cards {
					names = append(names, item.Name)
				}
				c.Header("X-Study-Result", "catalog")
				c.JSON(http.StatusOK, lesson.Answer{Title: "课程导航", Message: fmt.Sprintf(
					"你可以问概念、战法的前提和失效条件，也可以做练习。当前整理了 %d 个教学主题，包括%s。你可以从其中一个主题开始，也可以直接问自己遇到的问题。",
					len(names), strings.Join(names, "、"))})
				return
			}
			answer, err := studyQuestion(c, db, encoder, req.Question, req.Previous, card, inference)
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "课程证据校验或查询失败"})
				return
			}
			c.JSON(http.StatusOK, answer)
			return
		}
		if lesson.Boundary(req.Question) == "" && (req.Mode == "search" || req.Mode == "extract" || card == nil) {
			var rows []lesson.Source
			var notice string
			var err error
			if req.Mode == "extract" && card != nil {
				var answer lesson.Answer
				answer, err = lesson.Ask(ctx, db, cards, req.Question, req.Previous)
				rows = answer.Sources
				notice = "单课引文筛选"
			} else {
				rows, notice, err = retrieval.Search(ctx, db, encoder, req.Question)
			}
			if err != nil {
				c.Status(500)
				return
			}
			if req.Mode == "extract" && len(rows) > 0 {
				a, err := inference.Extract(ctx, req.Question, rows, card)
				if err == nil {
					a.Message = notice + " · " + a.Message
					if card != nil && len(a.Points) > 0 {
						a.Topic = card.ID
						a.Sources = rows
						a.Message += " 下方附本课教学卡，便于核对其他条件。"
						a.Points = append(a.Points, card.Points...)
					}
					c.JSON(200, a)
					return
				}
				notice += " · 推理模型暂不可用，改为显示候选原文。"
			}
			if len(rows) == 0 {
				notice += " · 未找到课程依据。"
			} else {
				notice += " · 相关段落仅供核对。"
			}
			c.JSON(200, lesson.Answer{Title: "查找课程原文", Message: notice, Sources: rows})
			return
		}
		a, err := lesson.Ask(ctx, db, cards, req.Question, req.Previous)
		if err != nil {
			c.JSON(500, gin.H{"error": "课程证据校验或查询失败"})
			return
		}
		c.JSON(200, a)
	})
	static, err := fs.Sub(assets, "web/dist")
	if err != nil {
		panic(err)
	}
	index, err := fs.ReadFile(static, "index.html")
	if err != nil {
		panic(fmt.Errorf("读取首页: %w", err))
	}
	r.StaticFS("/assets", http.FS(mustAssets(static)))
	r.GET("/", func(c *gin.Context) { c.Data(200, "text/html; charset=utf-8", index) })
	r.NoRoute(func(c *gin.Context) { c.JSON(404, gin.H{"error": "未找到资源"}) })
	return r
}
func mustAssets(root fs.FS) fs.FS {
	sub, err := fs.Sub(root, "assets")
	if err != nil {
		panic(err)
	}
	return sub
}
