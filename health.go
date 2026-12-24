package opengo

import (
	"context"
	"net/http"
	"time"
)

// HealthCheck probes one dependency (Postgres, Redis, RabbitMQ…).
type HealthCheck struct {
	Name    string
	Check   func(ctx context.Context) error
	Timeout time.Duration // default 2s
}

// Health registers liveness and readiness probes on r:
//
//	GET /health/liveness   -> 200 {"status":"ok"}
//	GET /health/readiness  -> 200 {"status":"ok"} | 503 {"status":"<name> unavailable"}
//
// Readiness turns 503 as soon as a graceful shutdown starts so load
// balancers drain the instance. Probes bypass the envelope on purpose:
// orchestrators expect a tiny, stable body.
func (a *App) Health(r Router, checks ...HealthCheck) {
	if r == nil {
		r = a
	}
	r.GET("/health/liveness", func(c *Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	}).Hide()
	r.GET("/health/readiness", func(c *Context) error {
		if a.ShuttingDown() {
			return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "shutting down"})
		}
		for _, hc := range checks {
			timeout := hc.Timeout
			if timeout <= 0 {
				timeout = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(c.Context(), timeout)
			err := hc.Check(ctx)
			cancel()
			if err != nil {
				return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": hc.Name + " unavailable"})
			}
		}
		return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
	}).Hide()
}
