package opengo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestProcessSoak is opt-in so the regular unit suite stays short.
func TestProcessSoak(t *testing.T) {
	if os.Getenv("OPENGO_SOAK_CHILD") == "1" {
		runSoakServer(t)
		return
	}
	if os.Getenv("OPENGO_SOAK_DURATION") == "" {
		t.Skip("set OPENGO_SOAK_DURATION to run the process soak")
	}
	duration := soakDuration(t, "OPENGO_SOAK_DURATION", 0)
	interval := soakDuration(t, "OPENGO_SOAK_RESTART_INTERVAL", 45*time.Second)
	if duration <= interval {
		t.Fatal("soak duration must exceed the restart interval")
	}

	const clients = 32
	const period = 80 * time.Millisecond
	transport := &http.Transport{MaxIdleConns: clients * 2, MaxIdleConnsPerHost: clients, MaxConnsPerHost: clients}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	control := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 7 * time.Second}
	defer transport.CloseIdleConnections()
	active := startSoakChild(t, control)
	var targetMu sync.RWMutex
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopWorkers := func() { stopOnce.Do(func() { close(stop) }) }
	var workers sync.WaitGroup
	defer func() { stopWorkers(); workers.Wait() }()

	workloads := soakWorkloads()
	type workerResult struct {
		completed, failed int
		firstError        error
		latencies         []time.Duration
	}
	results := make([]workerResult, clients)
	started := time.Now()
	for i := range clients {
		workers.Go(func() {
			out := &results[i]
			// Start workers throughout the pacing interval instead of sending
			// all requests in one burst on every tick.
			time.Sleep(period * time.Duration(i) / clients)
			tick := time.NewTicker(period)
			defer tick.Stop()
			for n := i; ; n++ {
				select {
				case <-stop:
					return
				case <-tick.C:
				}
				start := time.Now()
				targetMu.RLock()
				target := active
				target.inFlight.Add(1)
				targetMu.RUnlock()
				err := workloads[n%len(workloads)].check(client, target.url)
				target.inFlight.Done()
				if err != nil {
					out.failed++
					if out.firstError == nil {
						out.firstError = err
					}
					continue
				}
				out.completed++
				if n%16 == 0 {
					out.latencies = append(out.latencies, time.Since(start))
				}
			}
		})
	}

	var restarts int
	var peak soakStats
	timer := time.NewTimer(duration)
	defer timer.Stop()
	ticks := time.NewTicker(interval)
	defer ticks.Stop()
	for running := true; running; {
		select {
		case <-ticks.C:
			old := active
			old.sample(t, control, &peak)
			next := startSoakChild(t, control)
			targetMu.Lock()
			active = next
			targetMu.Unlock()
			old.inFlight.Wait()
			old.drain(t, control)
			restarts++
			t.Logf("restart %d passed at %s", restarts, time.Since(started).Round(time.Millisecond))
		case <-timer.C:
			running = false
		}
	}
	// Remove admissions before the last drain. Stop channel closure in the
	// deferred cleanup remains safe even if a drain or probe fails.
	stopWorkers()
	workers.Wait()
	loadElapsed := time.Since(started)
	active.sample(t, control, &peak)
	active.drain(t, control)

	var completed, failed int
	var samples []time.Duration
	for _, result := range results {
		completed += result.completed
		failed += result.failed
		samples = append(samples, result.latencies...)
		if result.firstError != nil {
			t.Error(result.firstError)
		}
	}
	if restarts == 0 || len(samples) == 0 {
		t.Fatal("soak produced no restart or latency samples")
	}
	slices.Sort(samples)
	t.Logf("elapsed=%s clients=%d successful=%d unexpected=%d req/s=%.1f p99=%s samples=%d restarts=%d peak_sampled_heap=%d bytes peak_sampled_goroutines=%d",
		loadElapsed.Round(time.Millisecond), clients, completed, failed, float64(completed)/loadElapsed.Seconds(),
		samples[(len(samples)-1)*99/100].Round(time.Microsecond), len(samples), restarts, peak.Heap, peak.Goroutines)
}

func soakDuration(t *testing.T, key string, fallback time.Duration) time.Duration {
	t.Helper()
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		t.Fatalf("%s must be a positive duration, got %q", key, value)
	}
	return d
}

type soakWorkload struct {
	method, path, payload, match string
	status                       int
}

func soakWorkloads() []soakWorkload {
	return []soakWorkload{
		{http.MethodGet, "/ping", "", "pong", http.StatusOK},
		{http.MethodGet, "/orgs/demo/projects/opal", "", "opal", http.StatusOK},
		{http.MethodPost, "/echo", soakJSON(1 << 10), soakJSON(1 << 10), http.StatusOK},
		{http.MethodPost, "/echo", soakJSON(16 << 10), soakJSON(16 << 10), http.StatusOK},
		{http.MethodGet, "/missing", "", `"errorCode":"ROUTE_NOT_FOUND"`, http.StatusNotFound},
		{http.MethodGet, "/dependency", "", `"success":false`, http.StatusServiceUnavailable},
		{http.MethodGet, "/events", "", "data: first\n\ndata: second\n\n", http.StatusOK},
	}
}

func soakJSON(size int) string { return `{"note":"` + strings.Repeat("a", size) + `"}` }

func (w soakWorkload) check(client *http.Client, url string) error {
	req, err := http.NewRequest(w.method, url+w.path, strings.NewReader(w.payload))
	if err != nil {
		return err
	}
	if w.payload != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 32<<10))
	if err != nil || res.StatusCode != w.status || !bytes.Contains(data, []byte(w.match)) {
		return fmt.Errorf("%s %s: status=%d want=%d response_bytes=%d read_error=%v", w.method, w.path, res.StatusCode, w.status, len(data), err)
	}
	return nil
}

type soakStats struct {
	Heap       uint64
	Goroutines int
}

type soakChild struct {
	url, addr string
	inFlight  sync.WaitGroup
	input     io.WriteCloser
	done      chan struct{}
	waitErr   error
	stdout    bytes.Buffer
	stderr    bytes.Buffer
}

func startSoakChild(t *testing.T, control *http.Client) *soakChild {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestProcessSoak$")
	cmd.Env = append(os.Environ(), "OPENGO_SOAK_CHILD=1")
	child := &soakChild{done: make(chan struct{})}
	cmd.Stderr = &child.stderr
	child.input, err = cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	address := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(output)
		line, _ := reader.ReadString('\n')
		address <- strings.TrimSpace(line)
		_, _ = io.Copy(&child.stdout, reader)
		child.waitErr = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() {
		_ = child.input.Close()
		select {
		case <-child.done:
		default:
			_ = cmd.Process.Kill()
			<-child.done
		}
	})
	select {
	case child.addr = <-address:
		if _, _, err := net.SplitHostPort(child.addr); err != nil {
			t.Fatalf("invalid soak process address %q", child.addr)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("soak server did not start")
	}
	child.url = "http://" + child.addr
	child.awaitReadiness(t, control, http.StatusOK)
	return child
}

func (c *soakChild) awaitReadiness(t *testing.T, client *http.Client, want int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		res, err := client.Get(c.url + "/health/readiness")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == want {
				return
			}
		}
	}
	t.Fatalf("%s readiness did not return %d", c.url, want)
}

func (c *soakChild) sample(t *testing.T, client *http.Client, peak *soakStats) {
	t.Helper()
	res, err := client.Get(c.url + "/soak/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var stats soakStats
	if err := json.NewDecoder(res.Body).Decode(&stats); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("resource sample status=%d error=%v", res.StatusCode, err)
	}
	peak.Heap = max(peak.Heap, stats.Heap)
	peak.Goroutines = max(peak.Goroutines, stats.Goroutines)
}

func (c *soakChild) drain(t *testing.T, client *http.Client) {
	t.Helper()
	res, err := client.Get(c.url + "/soak/hold")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	if first, err := reader.ReadString('\n'); err != nil || first != "data: held\n" || res.StatusCode != http.StatusOK {
		t.Fatalf("in-flight stream did not start: status=%d line=%q err=%v", res.StatusCode, first, err)
	}
	if _, err := io.WriteString(c.input, "stop\n"); err != nil {
		t.Fatal(err)
	}
	c.awaitReadiness(t, client, http.StatusServiceUnavailable)
	deadline := time.Now().Add(4 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", c.addr, 100*time.Millisecond)
		if err != nil {
			break
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("draining process kept accepting connections")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := io.WriteString(c.input, "release\n"); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(reader); err != nil || string(rest) != "\ndata: finished\n\n" {
		t.Fatalf("in-flight stream did not drain: %q, %v", rest, err)
	}
	select {
	case <-c.done:
		if c.waitErr != nil {
			t.Fatalf("soak process failed: %v\n%s%s", c.waitErr, c.stdout.String(), c.stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("drained process did not exit")
	}
}

func runSoakServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer cancel()
		defer close(release)
		commands := bufio.NewScanner(os.Stdin)
		for commands.Scan() {
			switch commands.Text() {
			case "stop":
				cancel()
			case "release":
				return
			}
		}
	}()
	app := New(Config{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Server: ServerConfig{DrainDelay: 750 * time.Millisecond, ShutdownTimeout: 5 * time.Second},
	})
	app.Health(nil)
	app.GET("/ping", func(c *Context) error { return c.String(http.StatusOK, "pong") })
	app.GET("/orgs/{org}/projects/{project}", func(c *Context) error { return c.String(http.StatusOK, c.Param("project")) })
	app.POST("/echo", func(c *Context) error {
		var data struct {
			Note string `json:"note" validate:"required"`
		}
		if err := c.BindBody(&data); err != nil {
			return err
		}
		return c.JSON(http.StatusOK, data)
	})
	app.GET("/dependency", func(c *Context) error { return ServiceUnavailable("synthetic dependency unavailable") })
	app.GET("/events", func(c *Context) error {
		stream := c.SSE()
		if err := stream.Send(SSEvent{Data: "first"}); err != nil {
			return err
		}
		return stream.Send(SSEvent{Data: "second"})
	})
	app.GET("/soak/hold", func(c *Context) error {
		stream := c.SSE()
		if err := stream.Send(SSEvent{Data: "held"}); err != nil {
			return err
		}
		<-release
		if err := stream.Send(SSEvent{Data: "finished"}); err != nil {
			return err
		}
		close(finished)
		return nil
	})
	app.GET("/soak/stats", func(c *Context) error {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return c.JSON(http.StatusOK, soakStats{Heap: stats.HeapAlloc, Goroutines: runtime.NumGoroutine()})
	})
	hooks := 0
	app.OnShutdown(func(context.Context) error {
		hooks++
		select {
		case <-finished:
			return nil
		default:
			return fmt.Errorf("shutdown hook ran before the held stream finished")
		}
	})
	fmt.Println(listener.Addr())
	if err := app.Serve(ctx, listener); err != nil {
		t.Fatal(err)
	}
	if hooks != 1 {
		t.Fatalf("shutdown hooks ran %d times", hooks)
	}
}
