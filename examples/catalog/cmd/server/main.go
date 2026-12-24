// Command server runs an example catalog service built on opengo.
//
//	go run ./examples/catalog/cmd/server
//	curl localhost:8080/api/v1/stores/3f2b1c9e-8d4a-4b6f-9e2d-1a2b3c4d5e6f/products
package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/examples/catalog/internal/product/application/usecase"
	"github.com/ulims/opengo/examples/catalog/internal/product/infrastructure/persistence"
	producthttp "github.com/ulims/opengo/examples/catalog/internal/product/transport/http"
	"github.com/ulims/opengo/middleware"
)

type Principal struct {
	UserID     string
	SystemRole string
	Profile    string
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	app := NewApp(logger)
	addr := getenv("HTTP_ADDR", ":8080")
	if err := app.Start(addr); err != nil {
		logger.Error("server stopped", slog.Any("error", err))
		os.Exit(1)
	}
}

// NewApp wires the service; kept separate from main for tests.
func NewApp(logger *slog.Logger) *opengo.App {
	app := opengo.New(opengo.Config{
		Name:        "catalog-service",
		Version:     "1.0.0",
		Environment: getenv("APP_ENV", "development"),
		Logger:      logger,
		ErrorMapper: producthttp.MapError,
		Server:      opengo.ServerConfig{ShutdownTimeout: 15 * time.Second},
	})

	// Middleware shared by all requests.
	app.Use(
		middleware.ClientIP(strings.Split(getenv("TRUSTED_PROXY_CIDRS", ""), ",")...),
		middleware.RequestID(),
		middleware.Logger(middleware.LoggerConfig{Skip: middleware.SkipInfra}),
		middleware.Recover(),
		middleware.Secure(),
		middleware.CORS(middleware.CORSConfig{AllowOrigins: []string{"http://localhost:3000"}, AllowCredentials: true}),
		middleware.Timing(),
		middleware.Gzip(),
		middleware.Timeout(30*time.Second),
	)

	app.Health(nil, opengo.HealthCheck{Name: "postgres", Check: func(context.Context) error { return nil }})

	auth := middleware.Auth(middleware.AuthConfig{Optional: true, Authenticate: demoAuthenticate})
	staffOnly := middleware.RequireRoles(func(p Principal) []string {
		return []string{p.SystemRole, p.Profile}
	}, "vendor", "admin")

	products := usecase.NewProducts(persistence.NewMemory(), middleware.NewUUID)

	api := app.Group("/api/v1", auth)
	api.Register(producthttp.NewModule(products, staffOnly))

	// Spec generated from the typed handlers above; open it in any OpenAPI viewer.
	app.ServeOpenAPI("/openapi.json", opengo.OpenAPIConfig{
		Title: "Catalog Service", Description: "Products per store.", BearerAuth: true,
	})

	app.OnShutdown(func(ctx context.Context) error {
		logger.Info("closing resources (db pools, rmq consumers)")
		return nil
	})
	return app
}

// demoAuthenticate checks the example service's demo bearer tokens.
func demoAuthenticate(c *opengo.Context) (any, error) {
	token, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	if !ok || token == "" {
		return nil, opengo.Unauthorized("Missing bearer token")
	}
	switch token {
	case "vendor-token":
		return Principal{UserID: "user-1", Profile: "vendor"}, nil
	case "customer-token":
		return Principal{UserID: "user-2", Profile: "customer"}, nil
	}
	return nil, opengo.Unauthorized("Invalid or expired token")
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
