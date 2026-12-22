package server

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// openapi.json.gz is the contract as the TypeScript engine publishes it, written by scripts/oracle/openapi.vec.ts. It names
// the routes that answer 501 here too: clients are generated from the whole API.
//
//go:embed openapi.json.gz
var openapiGZ []byte

func contract() ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(openapiGZ))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) error {
	send := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(s.document)
	})
	if s.Config.Production() { // it names every administrative route
		s.Auth.MetricsAccess("admin")(send).ServeHTTP(w, r)
		return nil
	}
	send.ServeHTTP(w, r)
	return nil
}

// appleApps is the document with which iOS offers a saved password in the shop's own app.
func (s *Server) appleApps(w http.ResponseWriter, _ *http.Request) error {
	raw, _ := s.Config.Lookup("AASA_APP_IDS")
	var ids []string
	for id := range strings.SplitSeq(raw, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return httpx.NewError(http.StatusNotFound, "NOT_FOUND", "not found")
	}
	type apps struct {
		Apps []string `json:"apps"`
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Web apps `json:"webcredentials"`
	}{apps{ids}})
}

type passes struct {
	Active  int64 `json:"active"`
	Overdue int64 `json:"overdue"`
}

type pools struct {
	Requests tenancy.Gauge `json:"requests"`
	Jobs     tenancy.Gauge `json:"jobs"`
	Locks    tenancy.Gauge `json:"locks"`
	Advisory tenancy.Gauge `json:"advisory"`
}

type readiness struct {
	Status string  `json:"status"`
	DB     string  `json:"db"`
	Pools  *pools  `json:"pools,omitempty"`
	Jobs   *passes `json:"jobs,omitempty"`
}

func (s *Server) passes() (p passes) {
	if s.Jobs != nil {
		p.Active, p.Overdue = s.Jobs()
	}
	return p
}

// readyz asks the database. The counts are for operators: only who may read the metrics gets them.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	out := readiness{Status: "ok", DB: "ok"}
	status := http.StatusOK
	if err := s.DB.Ping(ctx); err != nil {
		s.Log.Error("readiness: database ping failed", "err", err)
		out, status = readiness{Status: "unavailable", DB: "error"}, http.StatusServiceUnavailable
	}
	s.Auth.MetricsAccess(s.Config.MetricsAccess)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		g, p := s.DB.Gauges(), s.passes()
		out.Pools, out.Jobs = &pools{g["requests"], g["jobs"], g["locks"], g["advisory"]}, &p
	})).ServeHTTP(discard{http.Header{}}, r)
	return httpx.WriteJSON(w, status, out)
}

// discard is a response nobody reads.
type discard struct{ h http.Header }

func (d discard) Header() http.Header         { return d.h }
func (d discard) Write(b []byte) (int, error) { return len(b), nil }
func (d discard) WriteHeader(int)             {}

// ── metrics ──

// The series are bounded: a route is its template, never a path, and a status is its class.
type series struct{ method, route, class string }

type histogram struct {
	counts []uint64
	sum    float64
	count  uint64
}

type metrics struct {
	inFlight atomic.Int64
	mu       sync.Mutex
	requests map[series]*histogram
}

func buckets() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
}

func (m *metrics) observe(k series, seconds float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.requests[k]
	if h == nil {
		h = &histogram{counts: make([]uint64, len(buckets()))}
		m.requests[k] = h
	}
	h.sum += seconds
	h.count++
	for i, b := range buckets() {
		if seconds <= b {
			h.counts[i]++
		}
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// measured times one route.
func (s *Server) measured(route string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.metrics.inFlight.Add(1)
		started, seen := time.Now(), &statusWriter{ResponseWriter: w}
		defer func() {
			s.metrics.inFlight.Add(-1)
			class := "5xx" // a handler that panics has written nothing yet
			if seen.status > 0 {
				class = strconv.Itoa(seen.status/100) + "xx"
			}
			s.metrics.observe(series{r.Method, route, class}, time.Since(started).Seconds())
		}()
		next(seen, r)
	}
}

func (s *Server) metricsPage(w http.ResponseWriter, r *http.Request) error {
	s.Auth.MetricsAccess(s.Config.MetricsAccess)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = io.WriteString(w, s.render(r.Context()))
	})).ServeHTTP(w, r)
	return nil
}

// render writes the Prometheus text. Families that describe Node have no counterpart here and are absent.
func (s *Server) render(ctx context.Context) string {
	var b strings.Builder
	head := func(name, kind, help string) { fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind) }
	number := func(v float64) string {
		if v == math.Trunc(v) {
			return strconv.FormatFloat(v, 'f', 0, 64)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	const requests = "sellright_http_request_duration_seconds"
	head(requests, "histogram", "HTTP request duration (monotonic), by route template")
	s.metrics.mu.Lock()
	keys := make([]series, 0, len(s.metrics.requests))
	for k := range s.metrics.requests {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b series) int { return strings.Compare(a.route+a.method+a.class, b.route+b.method+b.class) })
	for _, k := range keys {
		h, labels := s.metrics.requests[k], fmt.Sprintf(`method=%q,route=%q,status_class=%q`, k.method, k.route, k.class)
		for i, le := range buckets() {
			fmt.Fprintf(&b, "%s_bucket{%s,le=%q} %d\n", requests, labels, number(le), h.counts[i])
		}
		fmt.Fprintf(&b, "%s_bucket{%s,le=\"+Inf\"} %d\n%s_sum{%s} %s\n%s_count{%s} %d\n", requests, labels, h.count, requests, labels, strconv.FormatFloat(h.sum, 'g', -1, 64), requests, labels, h.count)
	}
	s.metrics.mu.Unlock()
	gauge := func(name, help string, v int64) { head(name, "gauge", help); fmt.Fprintf(&b, "%s %d\n", name, v) }
	gauge("sellright_http_requests_in_flight", "Requests currently being served", s.metrics.inFlight.Load())
	head("sellright_db_pool_connections", "gauge", "Pool connections by state (max is the configured ceiling)")
	all := s.DB.Gauges()
	for _, name := range []string{"requests", "jobs", "locks", "advisory"} {
		g := all[name]
		for _, state := range []struct {
			name string
			n    int64
		}{{"max", int64(g.Max)}, {"total", int64(g.Total)}, {"idle", int64(g.Idle)}, {"active", int64(g.Total - g.Idle)}, {"waiting", g.Waiting}} {
			fmt.Fprintf(&b, "sellright_db_pool_connections{pool=%q,state=%q} %d\n", name, state.name, state.n)
		}
	}
	if n, ok := residentBytes(); ok {
		gauge("sellright_process_resident_memory_bytes", "Resident set size", n)
	}
	p := s.passes()
	gauge("sellright_jobs_active_passes", "Job passes holding an admission slot", p.Active)
	gauge("sellright_jobs_overdue_passes", "Admitted job passes past JOBS_PASS_DEADLINE_MS (still holding their slots)", p.Overdue)
	var pending, dead int64
	if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FILTER (WHERE status = 'pending'), count(*) FILTER (WHERE status = 'dead') FROM edge_purge_pending").Scan(&pending, &dead)
	}); err == nil { // otherwise the scrape goes on without it
		head("sellright_edge_purge_queue_rows", "gauge", "Durable edge-purge rows by status (dead rows need operator attention)")
		fmt.Fprintf(&b, "sellright_edge_purge_queue_rows{status=\"pending\"} %d\nsellright_edge_purge_queue_rows{status=\"dead\"} %d\n", pending, dead)
	}
	return b.String()
}

func residentBytes() (int64, bool) {
	raw, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(raw))
	if len(f) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(f[1], 10, 64)
	return pages * int64(os.Getpagesize()), err == nil
}
