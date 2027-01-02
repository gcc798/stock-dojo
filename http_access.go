package main

import (
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"
)

// httpAccess 保存反向代理公开地址及应用层访问凭据。
type httpAccess struct {
	origin   string // 允许浏览器发起同源请求的公开 HTTPS 来源
	password string // 由服务进程环境注入的访问密码
}

func httpAccessFrom(addr string, get func(string, string) string) (httpAccess, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
		return httpAccess{}, errors.New("STOCK_DOJO_ADDR 必须使用回环地址，远程访问通过同机 HTTPS 反向代理")
	}
	access := httpAccess{origin: get("STOCK_DOJO_PUBLIC_ORIGIN", ""), password: get("STOCK_DOJO_ACCESS_PASSWORD", "")}
	if access.origin == "" && access.password == "" {
		return access, nil
	}
	u, err := url.Parse(access.origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || access.origin != "https://"+u.Host {
		return httpAccess{}, errors.New("STOCK_DOJO_PUBLIC_ORIGIN 必须为完整 HTTPS 来源，例如 https://dojo.example.com")
	}
	if access.password == "" {
		return httpAccess{}, errors.New("设置 STOCK_DOJO_PUBLIC_ORIGIN 时必须提供 STOCK_DOJO_ACCESS_PASSWORD")
	}
	return access, nil
}

// authorizeHTTP 在公开部署模式保护整个应用，包括静态入口、SSE 和写入路由。
func (a httpAccess) authorizeHTTP() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.password != "" {
			user, password, ok := c.Request.BasicAuth()
			if !ok || user != "dojo" || subtle.ConstantTimeCompare([]byte(password), []byte(a.password)) != 1 {
				c.Header("WWW-Authenticate", `Basic realm="stock-dojo", charset="UTF-8"`)
				c.AbortWithStatus(http.StatusUnauthorized)
				return
			}
		}
		c.Next()
	}
}
