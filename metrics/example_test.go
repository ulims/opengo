package metrics_test

import (
	"fmt"
	"net/http/httptest"
	"strings"

	"github.com/ulims/opengo"
	"github.com/ulims/opengo/metrics"
)

func Example() {
	m := metrics.New(metrics.Config{Namespace: "shop", NoRuntime: true})
	app := opengo.New()
	app.Use(m.Middleware())
	app.GET("/items/{id}", func(c *opengo.Context) error { return c.String(200, "ok") })

	for _, id := range []string{"1", "2", "3"} {
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/items/"+id, nil))
	}
	for line := range strings.SplitSeq(string(m.Render()), "\n") {
		if strings.HasPrefix(line, "shop_http_requests_total{") {
			fmt.Println(line)
		}
	}
	// Output: shop_http_requests_total{method="GET",route="/items/{id}",status="200"} 3
}
