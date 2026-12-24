// Package metrics records RED metrics (rate, errors, duration) for an opengo
// app and serves them in the Prometheus text format, with no dependencies.
//
//	m := metrics.New(metrics.Config{Namespace: "catalog", ConstLabels: map[string]string{"service": "store"}})
//	app.Use(m.Middleware())
//	app.GET("/metrics", m.Endpoint())
//
// Requests are labelled by method, route pattern (never the raw path, so
// cardinality stays bounded) and status. Recording allocates nothing.
package metrics

import (
	"bytes"
	"math"
	"net/http"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ulims/opengo"
)

// DefaultBuckets are the request-duration bucket bounds, in seconds.
var DefaultBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

// Config configures a Collector.
type Config struct {
	// Namespace prefixes every metric name ("catalog" gives
	// catalog_http_requests_total).
	Namespace string
	// ConstLabels are added to every series (service, region…).
	ConstLabels map[string]string
	// Buckets are the duration histogram bounds in seconds (DefaultBuckets).
	Buckets []float64
	// Skip excludes requests (health probes, the metrics route itself).
	Skip func(*opengo.Context) bool
	// NoRuntime turns off the go_goroutines / heap / GC gauges.
	NoRuntime bool
}

// Collector holds the recorded series.
type Collector struct {
	cfg      Config
	prefix   string
	consts   string // pre-rendered `k="v",` pairs
	buckets  []float64
	inFlight atomic.Int64

	mu     sync.Mutex                      // serialises inserts
	series atomic.Pointer[map[key]*series] // copy-on-write; reads are lock-free
}

type key struct {
	method, route string
	status        int
}

type series struct {
	count    atomic.Uint64
	nanos    atomic.Int64    // duration sum
	bytes    atomic.Uint64   // response size sum
	perBound []atomic.Uint64 // non-cumulative; the last slot is +Inf
}

// New creates a Collector.
func New(cfgs ...Config) *Collector {
	var cfg Config
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	m := &Collector{cfg: cfg, buckets: cfg.Buckets}
	if len(m.buckets) == 0 {
		m.buckets = DefaultBuckets
	}
	m.buckets = slices.Clone(m.buckets)
	slices.Sort(m.buckets)
	if cfg.Namespace != "" {
		m.prefix = cfg.Namespace + "_"
	}
	names := make([]string, 0, len(cfg.ConstLabels))
	for k := range cfg.ConstLabels {
		names = append(names, k)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString(k + `="` + escape(cfg.ConstLabels[k]) + `",`)
	}
	m.consts = b.String()
	empty := map[key]*series{}
	m.series.Store(&empty)
	return m
}

// Middleware records every request. Register it first (app.Use) so it sees
// the final status, including errors and panics rendered further in.
func (m *Collector) Middleware() opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(c *opengo.Context) error {
			if m.cfg.Skip != nil && m.cfg.Skip(c) {
				return next(c)
			}
			m.inFlight.Add(1)
			defer m.inFlight.Add(-1) // also on a panic with no Recover inside
			start := time.Now()
			if err := next(c); err != nil {
				c.Error(err) // render now, so the status is known
			}
			m.observe(c, time.Since(start))
			return nil
		}
	}
}

func (m *Collector) observe(c *opengo.Context, d time.Duration) {
	res := c.Response()
	status := res.Status()
	if status == 0 {
		status = http.StatusOK
	}
	route := c.RoutePattern()
	if route == "" {
		route = "unmatched"
	}
	k := key{method: methodLabel(c.Method()), route: route, status: status}
	s := (*m.series.Load())[k]
	if s == nil {
		s = m.insert(k)
	}
	s.count.Add(1)
	s.nanos.Add(int64(d))
	if n := res.Size(); n > 0 {
		s.bytes.Add(uint64(n))
	}
	secs := d.Seconds()
	i := 0
	for i < len(m.buckets) && secs > m.buckets[i] {
		i++
	}
	s.perBound[i].Add(1)
}

func (m *Collector) insert(k key) *series {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := *m.series.Load()
	if s := cur[k]; s != nil {
		return s
	}
	next := make(map[key]*series, len(cur)+1)
	for kk, v := range cur {
		next[kk] = v
	}
	s := &series{perBound: make([]atomic.Uint64, len(m.buckets)+1)}
	next[k] = s
	m.series.Store(&next)
	return s
}

// methodLabel keeps arbitrary client-sent methods out of the label set.
func methodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		http.MethodHead, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// Endpoint serves the metrics (app.GET("/metrics", m.Endpoint())).
func (m *Collector) Endpoint() opengo.HandlerFunc {
	return func(c *opengo.Context) error {
		c.SetHeader("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, err := c.Writer().Write(m.Render())
		return err
	}
}

// Handler is Endpoint as a net/http handler, for a separate metrics port.
func (m *Collector) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(m.Render())
	})
}

// Render returns the current metrics in the Prometheus text format.
func (m *Collector) Render() []byte {
	snap := *m.series.Load()
	keys := make([]key, 0, len(snap))
	for k := range snap {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int {
		if c := strings.Compare(a.route, b.route); c != 0 {
			return c
		}
		if c := strings.Compare(a.method, b.method); c != 0 {
			return c
		}
		return a.status - b.status
	})
	var b bytes.Buffer
	labels := func(k key) string {
		return "{" + m.consts + `method="` + k.method + `",route="` + escape(k.route) + `",status="` + strconv.Itoa(k.status) + `"`
	}

	name := m.prefix + "http_requests_total"
	header(&b, name, "counter", "Total HTTP requests by method, route pattern and status.")
	for _, k := range keys {
		b.WriteString(name + labels(k) + "} " + strconv.FormatUint(snap[k].count.Load(), 10) + "\n")
	}

	name = m.prefix + "http_request_duration_seconds"
	header(&b, name, "histogram", "HTTP request latency in seconds.")
	for _, k := range keys {
		s, l := snap[k], labels(k)
		var cum uint64
		for i, le := range m.buckets {
			cum += s.perBound[i].Load()
			b.WriteString(name + "_bucket" + l + `,le="` + formatFloat(le) + `"} ` + strconv.FormatUint(cum, 10) + "\n")
		}
		cum += s.perBound[len(m.buckets)].Load()
		b.WriteString(name + "_bucket" + l + `,le="+Inf"} ` + strconv.FormatUint(cum, 10) + "\n")
		b.WriteString(name + "_sum" + l + "} " + formatFloat(time.Duration(s.nanos.Load()).Seconds()) + "\n")
		b.WriteString(name + "_count" + l + "} " + strconv.FormatUint(cum, 10) + "\n")
	}

	name = m.prefix + "http_response_size_bytes_total"
	header(&b, name, "counter", "Total HTTP response body bytes.")
	for _, k := range keys {
		b.WriteString(name + labels(k) + "} " + strconv.FormatUint(snap[k].bytes.Load(), 10) + "\n")
	}

	name = m.prefix + "http_requests_in_flight"
	header(&b, name, "gauge", "HTTP requests being served.")
	b.WriteString(name + constOnly(m.consts) + " " + strconv.FormatInt(m.inFlight.Load(), 10) + "\n")

	if !m.cfg.NoRuntime {
		m.renderRuntime(&b)
	}
	return b.Bytes()
}

var runtimeSamples = []struct{ metric, name, help string }{
	{"/sched/goroutines:goroutines", "go_goroutines", "Number of goroutines."},
	{"/memory/classes/heap/objects:bytes", "go_heap_objects_bytes", "Bytes in live and unswept heap objects."},
	{"/memory/classes/total:bytes", "go_memory_total_bytes", "Memory mapped by the Go runtime."},
	{"/gc/cycles/total:gc-cycles", "go_gc_cycles_total", "Completed GC cycles."},
}

func (m *Collector) renderRuntime(b *bytes.Buffer) {
	samples := make([]metrics.Sample, len(runtimeSamples))
	for i, r := range runtimeSamples {
		samples[i].Name = r.metric
	}
	metrics.Read(samples)
	for i, r := range runtimeSamples {
		var v string
		switch samples[i].Value.Kind() {
		case metrics.KindUint64:
			v = strconv.FormatUint(samples[i].Value.Uint64(), 10)
		case metrics.KindFloat64:
			v = formatFloat(samples[i].Value.Float64())
		default:
			continue // not supported by this Go version
		}
		typ := "gauge"
		if strings.HasSuffix(r.name, "_total") {
			typ = "counter"
		}
		header(b, r.name, typ, r.help)
		b.WriteString(r.name + constOnly(m.consts) + " " + v + "\n")
	}
}

func header(b *bytes.Buffer, name, typ, help string) {
	b.WriteString("# HELP " + name + " " + help + "\n# TYPE " + name + " " + typ + "\n")
}

func constOnly(consts string) string {
	if consts == "" {
		return ""
	}
	return "{" + strings.TrimSuffix(consts, ",") + "}"
}

func formatFloat(f float64) string {
	if math.IsInf(f, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// escape escapes a label value per the exposition format.
func escape(s string) string {
	if !strings.ContainsAny(s, "\\\"\n") {
		return s
	}
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}
