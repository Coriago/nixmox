// Package web serves the browser interface from the daemon.
package web

import (
	_ "embed"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/maxence-charriere/go-app/v11/pkg/app"

	"nixmox/internal/ui/browser"
	kit "nixmox/internal/ui/kit/web"
)

//go:embed icon.svg
var icon []byte

// Routes serves the application from a directory with app.wasm and wasm_exec.js.
// Without it the daemon only offers the API.
func Routes(assets string) func(*gin.Engine) {
	return func(r *gin.Engine) {
		for _, name := range []string{"app.wasm", "wasm_exec.js"} {
			if _, err := os.Stat(filepath.Join(assets, name)); err != nil {
				slog.Warn("the browser interface is not available", "error", err)
				return
			}
		}
		browser.Register()
		file := func(name, kind string) gin.HandlerFunc {
			return func(c *gin.Context) {
				c.Header("Cache-Control", "no-cache")
				c.Header("Content-Type", kind)
				c.File(filepath.Join(assets, name))
			}
		}
		page := &app.Handler{Name: "Nixmox", ShortName: "Nixmox", Title: "Nixmox", Description: "Manages NixOS hosts",
			Styles: []string{"/web/style.css"}, BackgroundColor: "#141517", ThemeColor: "#141517",
			Icon: app.Icon{Default: "/web/icon.svg", Large: "/web/icon.svg", SVG: "/web/icon.svg"}}
		r.GET("/web/app.wasm", file("app.wasm", "application/wasm"))
		r.GET("/wasm_exec.js", file("wasm_exec.js", "text/javascript"))
		r.GET("/web/style.css", func(c *gin.Context) {
			c.Header("Cache-Control", "no-cache")
			c.Data(http.StatusOK, "text/css; charset=utf-8", []byte(kit.Style()))
		})
		r.GET("/web/icon.svg", func(c *gin.Context) { c.Data(http.StatusOK, "image/svg+xml", icon) })
		// Everything else is an unknown API route, a page, or a file of go-app.
		r.NoRoute(func(c *gin.Context) {
			p := c.Request.URL.Path
			if c.Request.Method != http.MethodGet || p != "/" && p != "/ui" && !strings.HasPrefix(p, "/ui/") && strings.Count(p, ".") == 0 {
				c.JSON(http.StatusNotFound, gin.H{"error": "no such route"})
				return
			}
			c.Status(http.StatusOK)
			page.ServeHTTP(c.Writer, c.Request)
		})
	}
}
