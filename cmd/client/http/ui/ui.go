package ui

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/labstack/echo/v5"
)

// static/app.js is compiled from src, run `task generate-ui` after changing it
//
//go:embed static
var static embed.FS

// Register serves the management UI under /ui/. It talks to the same HTTP API as any other client
func Register(e *echo.Echo) error {
	files, err := fs.Sub(static, "static")
	if err != nil {
		return fmt.Errorf("opening static files: %w", err)
	}

	fileServer := http.StripPrefix("/ui/", http.FileServerFS(files))

	e.GET("/ui", func(c *echo.Context) error {
		// relative, so that it works behind a proxy which serves the API under a path
		return c.Redirect(http.StatusFound, "ui/")
	})
	e.GET("/ui/*", func(c *echo.Context) error {
		header := c.Response().Header()
		header.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Cache-Control", "no-cache")

		fileServer.ServeHTTP(c.Response(), c.Request())
		return nil
	})
	return nil
}
