package http

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo-otel/v5"
	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"github.com/swaggo/echo-swagger/v2"

	_ "github.com/0xB1a60/morodb/cmd/client/http/docs" // registers the swagger docs
	"github.com/0xB1a60/morodb/cmd/client/http/endpoints"
	"github.com/0xB1a60/morodb/cmd/client/http/mcp"
	"github.com/0xB1a60/morodb/cmd/client/http/ui"
	"github.com/0xB1a60/morodb/pkg/morodb"
)

// @title morodb API
// @version 0.1
// @BasePath /

// @tag.name keyspaces
// @tag.description Keyspace management
// @tag.name kvs
// @tag.description Reading, writing, listing and inspecting key-value pairs
// @tag.name watch
// @tag.description Change streams over SSE or WebSocket
// @tag.name snapshots
// @tag.description Frozen snapshot management
// @tag.name settings
// @tag.description Database settings
// @tag.name health
// @tag.description Health probes

type Config struct {
	Port int

	SwaggerDocsEnabled bool
	McpEnabled         bool
	UIEnabled          bool

	Version string
}

func Serve(ctx context.Context, cfg Config, db morodb.Database) error {
	e := echo.NewWithConfig(echo.Config{
		Router: echo.NewRouter(echo.RouterConfig{
			// without it path params stay percent-encoded when the URL has escapes like %2F,
			// so the key "a/b" would be stored as "a%2Fb"
			UnescapePathParamValues: true,
		}),
	})
	e.Use(echootel.NewMiddlewareWithConfig(echootel.Config{}))
	e.Use(internalErrorLogger())
	const maxRequestSize = 1 << 30 // 1GB
	e.Use(middleware.BodyLimit(maxRequestSize))
	e.Use(defaultJSONContentType())
	e.Logger = slog.Default()

	e.JSONSerializer = &SonicSerializer{}

	if cfg.SwaggerDocsEnabled {
		e.GET("/swagger/*", echoSwagger.WrapHandler)
	}

	e.GET("/readyz", readinessHandler)
	e.GET("/healthz", livenessHandler)

	endpoints.New(ctx, db).Register(e)

	if cfg.McpEnabled {
		if err := mcp.Register(e, cfg.Version, db); err != nil {
			return fmt.Errorf("registering mcp: %w", err)
		}
	}

	if cfg.UIEnabled {
		if err := ui.Register(e); err != nil {
			return fmt.Errorf("registering ui: %w", err)
		}
	}

	return startConfig(cfg.Port).Start(ctx, e)
}

func startConfig(port int) echo.StartConfig {
	const (
		gracefulTimeout = 15 * time.Second
		headerTimeout   = 30 * time.Second
		idleTimeout     = 30 * time.Second
	)
	return echo.StartConfig{
		Address:         fmt.Sprintf(":%d", port),
		GracefulTimeout: gracefulTimeout,
		HideBanner:      true,
		BeforeServeFunc: func(s *http.Server) error {
			// echo limits the time to read a whole request, which fails large bodies on a slow connection
			s.ReadTimeout = 0
			s.ReadHeaderTimeout = headerTimeout
			s.IdleTimeout = idleTimeout
			return nil
		},
	}
}

// readinessHandler godoc
//
//	@Summary      Readiness probe
//	@Description  Reports whether the service is ready to accept traffic.
//	@Tags         health
//	@Produce      json
//	@Success      200  {object}  map[string]string  "Service is ready"
//	@Router       /readyz [get]
func readinessHandler(c *echo.Context) error {
	return statusOK(c)
}

// livenessHandler godoc
//
//	@Summary      Liveness probe
//	@Description  Reports whether the service process is alive and responding.
//	@Tags         health
//	@Produce      json
//	@Success      200  {object}  map[string]string  "Service is alive"
//	@Router       /healthz [get]
func livenessHandler(c *echo.Context) error {
	return statusOK(c)
}

func statusOK(c *echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{
		"status": "ok",
	})
}

func internalErrorLogger() echo.MiddlewareFunc {
	return middleware.RequestLoggerWithConfig(middleware.RequestLoggerConfig{
		LogLatency:       true,
		LogRemoteIP:      true,
		LogHost:          true,
		LogMethod:        true,
		LogURI:           true,
		LogRequestID:     true,
		LogUserAgent:     true,
		LogStatus:        true,
		LogContentLength: true,
		LogResponseSize:  true,
		HandleError:      true,
		LogValuesFunc: func(c *echo.Context, v middleware.RequestLoggerValues) error {
			if v.Error == nil || v.Status < 500 {
				return nil
			}

			slog.ErrorContext(c.Request().Context(), "Internal error",
				slog.String("method", v.Method),
				slog.String("uri", v.URI),
				slog.Int("status", v.Status),
				slog.Duration("latency", v.Latency),
				slog.String("host", v.Host),
				slog.String("bytes_in", v.ContentLength),
				slog.Int64("bytes_out", v.ResponseSize),
				slog.String("user_agent", v.UserAgent),
				slog.String("remote_ip", v.RemoteIP),
				slog.String("request_id", v.RequestID),
				slog.String("error", v.Error.Error()),
			)
			return nil
		},
	})
}
