package benchmarks

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/ulims/opengo"
)

const pilotWorkers = 16
const pilotPeriod = 400 * time.Millisecond

type pilotMeasurement struct {
	Completed int
	Failed    int
	Histogram [10001]uint64 `json:"-"`
}

func (m *pilotMeasurement) observe(elapsed time.Duration, ok bool) {
	if !ok {
		m.Failed++
		return
	}
	m.Completed++
	m.Histogram[min(int(elapsed/(100*time.Microsecond)), len(m.Histogram)-1)]++
}

func (m *pilotMeasurement) p99Micros() int {
	if m.Completed == 0 {
		return 0
	}
	var total uint64
	for i, count := range m.Histogram {
		total += count
		if total >= uint64((m.Completed*99+99)/100) {
			return (i + 1) * 100
		}
	}
	return 0
}

type pilotWorkload struct {
	name, method, path, body, contains string
	status                             int
}

type pilotResources struct {
	HeapBytes   uint64
	Goroutines  int
	Connections int64
}

// TestStagingPilot runs matched framework processes on an isolated loopback
// network. Set OPENGO_PILOT_DURATION to enable it.
func TestStagingPilot(t *testing.T) {
	if variant := os.Getenv("OPENGO_PILOT_CHILD"); variant != "" {
		runPilotServer(t, variant)
		return
	}
	if os.Getenv("OPENGO_PILOT_DURATION") == "" {
		t.Skip("set OPENGO_PILOT_DURATION to enable the staging pilot")
	}
	duration := pilotDuration(t, "OPENGO_PILOT_DURATION", 0)
	restartEvery := pilotDuration(t, "OPENGO_PILOT_RESTART", 45*time.Minute)
	faultEvery := pilotDuration(t, "OPENGO_PILOT_FAULT", 15*time.Minute)
	faultLength := pilotDuration(t, "OPENGO_PILOT_FAULT_LENGTH", time.Minute)
	reportEvery := pilotDuration(t, "OPENGO_PILOT_REPORT", time.Minute)
	if duration <= max(restartEvery, 3*faultEvery) || faultLength >= faultEvery {
		t.Fatal("duration must cover at least one restart and all three fault modes")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/timeout":
			<-r.Context().Done()
		case "/disconnect":
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		default:
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}
	}))
	defer upstream.Close()
	variants := []*pilotVariant{
		newPilotVariant(t, "opengo", upstream.URL),
		newPilotVariant(t, "gin", upstream.URL),
	}
	start := time.Now()
	t.Logf("pilot-start go=%s duration=%s workers_per_variant=%d target_rps_per_variant=%.0f restart=%s fault_interval=%s fault_length=%s",
		runtime.Version(), duration, pilotWorkers, float64(pilotWorkers)/pilotPeriod.Seconds(), restartEvery, faultEvery, faultLength)
	var runs sync.WaitGroup
	for _, variant := range variants {
		runs.Go(func() {
			variant.run(t, upstream.URL, start, duration, restartEvery, faultEvery, faultLength, reportEvery)
		})
	}
	runs.Wait()
}

func (v *pilotVariant) run(t *testing.T, upstream string, start time.Time, duration, restartEvery, faultEvery, faultLength, reportEvery time.Duration) {
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	v.load(ctx, &workers, start, faultEvery, faultLength)
	timer := time.NewTimer(time.Until(start.Add(duration)))
	defer timer.Stop()
	reports, restarts := time.NewTicker(reportEvery), time.NewTicker(restartEvery)
	defer reports.Stop()
	defer restarts.Stop()
	for {
		select {
		case <-reports.C:
			v.report(t, start, "progress")
		case <-restarts.C:
			if time.Since(start) < duration {
				v.restart(t, upstream)
			}
		case <-timer.C:
			cancel()
			workers.Wait()
			v.report(t, start, "final")
			for window := int64(1); time.Duration(window)*faultEvery+faultLength+pilotPeriod < duration; window++ {
				fault := v.faults[window]
				if fault == nil || fault.Attempts == 0 || fault.RecoveredMillis == nil {
					t.Errorf("%s did not verify recovery after fault window %d (%s)", v.name, window, pilotFaultMode(window))
				}
			}
			err := v.target.Load().drain()
			t.Logf("pilot-final-drain framework=%s error=%v", v.name, err)
			if err != nil {
				t.Errorf("%s final drain: %v", v.name, err)
			}
			return
		}
	}
}

func pilotDuration(t *testing.T, env string, fallback time.Duration) time.Duration {
	t.Helper()
	if value := os.Getenv(env); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d <= 0 {
			t.Fatalf("%s requires a positive duration", env)
		}
		return d
	}
	return fallback
}

func pilotWorkloads() []pilotWorkload {
	workloads := []pilotWorkload{
		{"static", "GET", "/health/liveness", "", `"status":"ok"`, 200},
		{"parameters", "GET", "/orgs/demo/projects/catalog", "", "catalog", 200},
		{"default_404", "GET", "/__pilot_missing", "", "", 404},
		{"stream", "GET", "/events", "", "data: first\n\ndata: second\n\n", 200},
		{"dependency", "GET", "/health/readiness", "", `"status":"ok"`, 200},
	}
	for _, workload := range httpWorkloads()[3:] {
		workloads = append(workloads, pilotWorkload{workload.name, workload.method, workload.path, workload.body, workload.want, workload.status})
	}
	return workloads
}

func (w pilotWorkload) withFault(elapsed, every, length time.Duration) pilotWorkload {
	window := elapsed / every
	if w.name != "dependency" || window == 0 || elapsed%every >= length {
		return w
	}
	mode := pilotFaultMode(int64(window))
	w.name = "dependency_" + mode
	w.path += "?fault=" + mode
	w.status, w.contains = 503, `"status":"unavailable"`
	return w
}

func pilotFaultMode(window int64) string {
	return [...]string{"status", "timeout", "disconnect"}[(window-1)%3]
}

type pilotFaultWindow struct {
	Mode            string
	Attempts        int
	Failed          int
	RecoveredMillis *int64
}

type pilotVariant struct {
	name            string
	target          atomic.Pointer[pilotProcess]
	client          *http.Client
	mu              sync.Mutex
	results         map[string]*pilotMeasurement
	firstErr        error
	restarts        int
	restartFailures int
	faults          map[int64]*pilotFaultWindow
}

func newPilotVariant(t *testing.T, name, upstream string) *pilotVariant {
	t.Helper()
	transport := &http.Transport{MaxIdleConns: 2 * pilotWorkers, MaxIdleConnsPerHost: pilotWorkers, MaxConnsPerHost: pilotWorkers}
	t.Cleanup(transport.CloseIdleConnections)
	v := &pilotVariant{name: name, client: &http.Client{Transport: transport, Timeout: 2 * time.Second}, results: make(map[string]*pilotMeasurement), faults: make(map[int64]*pilotFaultWindow)}
	child, err := startPilotProcess(t, name, upstream)
	if err != nil {
		t.Fatal(err)
	}
	v.target.Store(child)
	return v
}

func (v *pilotVariant) load(ctx context.Context, workers *sync.WaitGroup, start time.Time, faultEvery, faultLength time.Duration) {
	workloads := pilotWorkloads()
	for i := range pilotWorkers {
		workers.Go(func() {
			time.Sleep(pilotPeriod * time.Duration(i) / pilotWorkers)
			tick := time.NewTicker(pilotPeriod)
			defer tick.Stop()
			for n := i; ; n++ {
				select {
				case <-ctx.Done():
					return
				case when := <-tick.C:
					base := workloads[n%len(workloads)]
					elapsed := when.Sub(start)
					w := base.withFault(elapsed, faultEvery, faultLength)
					started := time.Now()
					target := v.target.Load()
					// Retired processes remain available for requests holding their read lock.
					target.admissions.RLock()
					var err error
					if target == v.target.Load() {
						err = target.check(v.client, w)
					} else {
						target.admissions.RUnlock()
						n--
						continue
					}
					target.admissions.RUnlock()
					v.mu.Lock()
					m := v.results[w.name]
					if m == nil {
						m = new(pilotMeasurement)
						v.results[w.name] = m
					}
					m.observe(time.Since(started), err == nil)
					if window := int64(elapsed / faultEvery); base.name == "dependency" && window > 0 {
						fault := v.faults[window]
						if fault == nil {
							fault = &pilotFaultWindow{Mode: pilotFaultMode(window)}
							v.faults[window] = fault
						}
						if w.name != base.name {
							fault.Attempts++
							if err != nil {
								fault.Failed++
							}
						} else if err == nil && fault.RecoveredMillis == nil {
							ms := time.Since(start.Add(time.Duration(window)*faultEvery + faultLength)).Milliseconds()
							fault.RecoveredMillis = &ms
						}
					}
					if err != nil && v.firstErr == nil {
						v.firstErr = err
					}
					v.mu.Unlock()
				}
			}
		})
	}
}

func (v *pilotVariant) restart(t *testing.T, upstream string) {
	t.Helper()
	started := time.Now()
	next, err := startPilotProcess(t, v.name, upstream)
	if err == nil {
		old := v.target.Swap(next)
		old.admissions.Lock()
		old.admissions.Unlock()
		err = old.drain()
		if err != nil {
			old.stop()
		}
	}
	if err != nil {
		v.restartFailures++
		t.Errorf("pilot-restart framework=%s completed=%d failed=%d duration=%s error=%v", v.name, v.restarts, v.restartFailures, time.Since(started).Round(time.Millisecond), err)
		return
	}
	v.restarts++
	t.Logf("pilot-restart framework=%s completed=%d failed=%d duration=%s", v.name, v.restarts, v.restartFailures, time.Since(started).Round(time.Millisecond))
}

func (v *pilotVariant) report(t *testing.T, start time.Time, phase string) {
	t.Helper()
	var resources pilotResources
	res, err := v.client.Get(v.target.Load().url + "/__pilot/resources")
	if err == nil {
		err = json.NewDecoder(res.Body).Decode(&resources)
		_ = res.Body.Close()
		if err == nil && res.StatusCode != http.StatusOK {
			err = fmt.Errorf("HTTP %d", res.StatusCode)
		}
	}
	if err != nil {
		t.Errorf("%s resource sample: %v", v.name, err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	type row struct {
		Completed int
		Failed    int
		P99Micros int
	}
	rows := make(map[string]row, len(v.results))
	faults := v.faults
	if phase != "final" {
		faults = make(map[int64]*pilotFaultWindow, 1)
		var latest int64
		for window := range v.faults {
			latest = max(latest, window)
		}
		if latest != 0 {
			faults[latest] = v.faults[latest]
		}
	}
	for name, m := range v.results {
		rows[name] = row{m.Completed, m.Failed, m.p99Micros()}
	}
	data, err := json.Marshal(struct {
		Phase           string
		Framework       string
		ElapsedSeconds  float64
		Restarts        int
		RestartFailures int
		Resources       pilotResources
		Workloads       map[string]row
		FaultWindows    map[int64]*pilotFaultWindow
	}{phase, v.name, time.Since(start).Seconds(), v.restarts, v.restartFailures, resources, rows, faults})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("pilot-report %s", data)
	if phase == "final" {
		if v.firstErr != nil {
			t.Errorf("%s first unexpected result: %v", v.name, v.firstErr)
		}
		for _, mode := range []string{"status", "timeout", "disconnect"} {
			if rows["dependency_"+mode].Completed == 0 {
				t.Errorf("%s did not verify the %s fault", v.name, mode)
			}
		}
	}
}

type pilotProcess struct {
	url, variant string
	input        io.WriteCloser
	process      *os.Process
	done         chan struct{}
	waitErr      error
	admissions   sync.RWMutex
}

func startPilotProcess(t *testing.T, variant, upstream string) (*pilotProcess, error) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(binary, "-test.run=^TestStagingPilot$")
	cmd.Env = append(os.Environ(), "OPENGO_PILOT_CHILD="+variant, "OPENGO_PILOT_UPSTREAM="+upstream)
	cmd.Stderr = os.Stderr
	p := &pilotProcess{variant: variant, done: make(chan struct{})}
	p.input, err = cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = p.input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = output.Close()
		_ = p.input.Close()
		return nil, err
	}
	p.process = cmd.Process
	t.Cleanup(p.stop)
	address := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(output)
		line, _ := reader.ReadString('\n')
		address <- strings.TrimSpace(line)
		_, _ = io.Copy(os.Stderr, reader)
		p.waitErr = cmd.Wait()
		close(p.done)
	}()
	select {
	case addr := <-address:
		if _, _, err := net.SplitHostPort(addr); err != nil {
			p.stop()
			return nil, fmt.Errorf("%s process did not announce a listener: %q", variant, addr)
		}
		p.url = "http://" + addr
	case <-time.After(5 * time.Second):
		p.stop()
		return nil, fmt.Errorf("%s process did not start", variant)
	}
	control := &http.Client{Timeout: time.Second}
	defer control.CloseIdleConnections()
	if err := p.check(control, pilotWorkload{"ready", "GET", "/health/readiness", "", `"status":"ok"`, 200}); err != nil {
		p.stop()
		return nil, err
	}
	return p, nil
}

func (p *pilotProcess) stop() {
	_ = p.input.Close()
	select {
	case <-p.done:
	default:
		_ = p.process.Kill()
		<-p.done
	}
}

func (p *pilotProcess) check(client *http.Client, w pilotWorkload) error {
	req, err := http.NewRequest(w.method, p.url+w.path, strings.NewReader(w.body))
	if err != nil {
		return err
	}
	if w.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 32<<10))
	if err != nil || res.StatusCode != w.status || !bytes.Contains(body, []byte(w.contains)) {
		return fmt.Errorf("%s %s: status=%d want=%d bytes=%d read_error=%v", p.variant, w.name, res.StatusCode, w.status, len(body), err)
	}
	return nil
}

func (p *pilotProcess) drain() error {
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	res, err := client.Get(p.url + "/__pilot/hold")
	if err != nil {
		return fmt.Errorf("start held stream: %w", err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != "data: held\n" {
		return fmt.Errorf("stream did not start: %q %v", line, err)
	}
	if _, err := io.WriteString(p.input, "stop\n"); err != nil {
		return fmt.Errorf("signal shutdown: %w", err)
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if err := p.check(client, pilotWorkload{"draining", "GET", "/health/readiness", "", "", 503}); err == nil {
			break
		} else if time.Now().After(deadline) {
			return fmt.Errorf("readiness did not report draining: %w", err)
		}
	}
	probe := &http.Client{Timeout: 300 * time.Millisecond, Transport: client.Transport}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		response, err := probe.Get(p.url + "/health/liveness")
		var dialErr *net.OpError
		if errors.As(err, &dialErr) && dialErr.Op == "dial" && !dialErr.Timeout() {
			break
		}
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		if time.Now().After(deadline) {
			return errors.New("listener kept accepting connections")
		}
	}
	if _, err := io.WriteString(p.input, "release\n"); err != nil {
		return fmt.Errorf("release held stream: %w", err)
	}
	if body, err := io.ReadAll(reader); err != nil || string(body) != "\ndata: finished\n\n" {
		return fmt.Errorf("stream did not finish: %q %v", body, err)
	}
	select {
	case <-p.done:
		return p.waitErr
	case <-time.After(5 * time.Second):
		return errors.New("child did not exit")
	}
}

type pilotListener struct {
	net.Listener
	connections atomic.Int64
}

func (l *pilotListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.connections.Add(1)
	return &pilotConn{Conn: conn, count: &l.connections}, nil
}

type pilotConn struct {
	net.Conn
	count *atomic.Int64
	once  sync.Once
}

func (c *pilotConn) Close() error {
	c.once.Do(func() { c.count.Add(-1) })
	return c.Conn.Close()
}

func runPilotServer(t *testing.T, variant string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &pilotListener{Listener: ln}
	defer listener.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	const drainDelay = 500 * time.Millisecond
	const shutdownTimeout = 4 * time.Second
	gin.SetMode(gin.ReleaseMode)
	gin.EnableJsonDecoderDisallowUnknownFields()
	g, o := httpRoutersWithConfig(opengo.Config{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Server: opengo.ServerConfig{DrainDelay: drainDelay, ShutdownTimeout: shutdownTimeout},
	})
	register := func(path string, h http.HandlerFunc) {
		g.GET(path, gin.WrapF(h))
		o.HandleFunc("GET "+path, h)
	}
	release, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer stop()
		defer close(release)
		commands := bufio.NewScanner(os.Stdin)
		for commands.Scan() {
			switch commands.Text() {
			case "stop":
				stop()
			case "release":
				return
			}
		}
	}()
	writeHealth := func(w http.ResponseWriter, code int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
	register("/health/liveness", func(w http.ResponseWriter, _ *http.Request) {
		writeHealth(w, 200, `{"status":"ok"}`)
	})
	upstream := &http.Client{Timeout: 100 * time.Millisecond}
	defer upstream.CloseIdleConnections()
	register("/health/readiness", func(w http.ResponseWriter, r *http.Request) {
		if ctx.Err() != nil {
			writeHealth(w, 503, `{"status":"draining"}`)
			return
		}
		mode := r.URL.Query().Get("fault")
		switch mode {
		case "", "status", "timeout", "disconnect":
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), "GET", os.Getenv("OPENGO_PILOT_UPSTREAM")+"/"+mode, nil)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		res, err := upstream.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
		if err != nil || res.StatusCode != http.StatusOK {
			writeHealth(w, 503, `{"status":"unavailable"}`)
			return
		}
		writeHealth(w, 200, `{"status":"ok"}`)
	})
	register("/events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, "data: second\n\n")
	})
	register("/__pilot/hold", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: held\n\n")
		_ = http.NewResponseController(w).Flush()
		<-release
		_, _ = io.WriteString(w, "data: finished\n\n")
		close(finished)
	})
	register("/__pilot/resources", func(w http.ResponseWriter, _ *http.Request) {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		_ = json.NewEncoder(w).Encode(pilotResources{stats.HeapAlloc, runtime.NumGoroutine(), listener.connections.Load()})
	})
	fmt.Println(listener.Addr().String())
	if variant == "opengo" {
		o.OnShutdown(func(context.Context) error {
			select {
			case <-finished:
				return nil
			default:
				return errors.New("shutdown hook ran before the stream finished")
			}
		})
		if err := o.Serve(ctx, listener); err != nil {
			t.Fatal(err)
		}
		return
	}
	server := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second}
	shutdown := make(chan error, 1)
	go func() {
		<-ctx.Done()
		time.Sleep(drainDelay)
		deadline, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		shutdown <- server.Shutdown(deadline)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
	if err := <-shutdown; err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("net/http shutdown returned before the stream finished")
	}
}
