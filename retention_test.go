package opengo_test

import (
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ulims/opengo"
)

// Measure a single long-lived instance independently of the restart soak.
func TestRetainedMemory(t *testing.T) {
	raw := os.Getenv("OPENGO_MEMORY_DURATION")
	if raw == "" {
		t.Skip("set OPENGO_MEMORY_DURATION to at least 10s")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration < 10*time.Second {
		t.Fatal("invalid OPENGO_MEMORY_DURATION")
	}
	app := opengo.New()
	app.GET("/items/{id}", func(c *opengo.Context) error { return c.String(200, c.Param("id")) })
	var count int
	batch := func() {
		for i := 0; i < 500; i++ {
			r := httptest.NewRequest("GET", "/items/catalog", nil)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != 200 || w.Body.String() != "catalog" {
				t.Fatal("response changed")
			}
			count++
		}
	}
	sample := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	batch()
	base := sample()
	start := time.Now()
	for i := 1; i <= 10; i++ {
		for time.Since(start) < duration*time.Duration(i)/10 {
			batch()
			time.Sleep(20 * time.Millisecond)
		}
		delta := sample() - base
		t.Logf("elapsed=%s requests=%d retained_delta=%d", time.Since(start).Round(time.Millisecond), count, delta)
		if delta > 16<<20 {
			t.Fatalf("retained heap grew by more than 16 MiB")
		}
	}
	runtime.KeepAlive(app)
}
