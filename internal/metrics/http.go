package metrics

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var durationBuckets = [...]float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type requestKey struct {
	method string
	route  string
	status int
}

type requestCounter struct {
	total atomic.Uint64
}

type requestHistogram struct {
	buckets  [len(durationBuckets)]atomic.Uint64
	count    atomic.Uint64
	sumNanos atomic.Uint64
}

type httpMetrics struct {
	mu         sync.RWMutex
	requests   map[requestKey]*requestCounter
	histograms map[requestKey]*requestHistogram
}

type httpSnapshot struct {
	requests   map[requestKey]uint64
	histograms map[requestKey]httpHistogramSnapshot
}

type httpHistogramSnapshot struct {
	buckets  [len(durationBuckets)]uint64
	count    uint64
	sumNanos uint64
}

// Instrument wraps next with RED metrics. Route labels are normalized before
// they reach the counter map, so request IDs and PR numbers cannot create new
// time series without bound.
func (m *Metrics) Instrument(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			m.http.observe(
				r.Method,
				NormalizeRoute(r.URL.Path),
				recorder.status,
				time.Since(started),
			)
		}()
		next.ServeHTTP(recorder, r)
	})
}

// NormalizeRoute collapses known dynamic API path segments into route
// templates. Unknown paths are returned unchanged; static frontend assets are
// finite and do not need route rewriting.
func NormalizeRoute(path string) string {
	if path == "" {
		return "/"
	}
	if path != "/" {
		path = strings.TrimSuffix(path, "/")
	}
	segments := strings.Split(path, "/")
	switch {
	case len(segments) == 5 && segments[1] == "api" && segments[2] == "v1" && segments[3] == "runs":
		return "/api/v1/runs/{id}"
	case len(segments) == 6 && segments[1] == "api" && segments[2] == "v1" && segments[3] == "pr" && segments[5] == "report":
		return "/api/v1/pr/{pr}/report"
	case path == "/" || path == "/healthz" || path == "/readyz" || path == "/metrics":
		return path
	case isStaticAPIRoute(path):
		return path
	case strings.HasPrefix(path, "/api/v1/"):
		return "/api/v1/{unmatched}"
	default:
		return "/static/{asset}"
	}
}

func isStaticAPIRoute(path string) bool {
	switch path {
	case "/api/v1/summary",
		"/api/v1/trends",
		"/api/v1/breakdown",
		"/api/v1/runs",
		"/api/v1/pods/breakdown",
		"/api/v1/teardown",
		"/api/v1/openmetrics",
		"/api/v1/passrate",
		"/api/v1/slowmode",
		"/api/v1/phases",
		"/api/v1/variants":
		return true
	default:
		return false
	}
}

func (m *httpMetrics) observe(method, route string, status int, elapsed time.Duration) {
	key := requestKey{method: method, route: route, status: status}

	m.mu.Lock()
	if m.requests == nil {
		m.requests = make(map[requestKey]*requestCounter)
	}
	if m.histograms == nil {
		m.histograms = make(map[requestKey]*requestHistogram)
	}
	request := m.requests[key]
	if request == nil {
		request = &requestCounter{}
		m.requests[key] = request
	}
	histogram := m.histograms[key]
	if histogram == nil {
		histogram = &requestHistogram{}
		m.histograms[key] = histogram
	}
	m.mu.Unlock()

	request.total.Add(1)
	histogram.count.Add(1)
	if elapsed > 0 {
		histogram.sumNanos.Add(uint64(elapsed.Nanoseconds()))
	}
	seconds := elapsed.Seconds()
	for i, upperBound := range durationBuckets {
		if seconds <= upperBound {
			histogram.buckets[i].Add(1)
		}
	}
}

func (m *httpMetrics) snapshot() httpSnapshot {
	out := httpSnapshot{
		requests:   make(map[requestKey]uint64),
		histograms: make(map[requestKey]httpHistogramSnapshot),
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	for key, counter := range m.requests {
		out.requests[key] = counter.total.Load()
	}
	for key, histogram := range m.histograms {
		var snap httpHistogramSnapshot
		for i := range durationBuckets {
			snap.buckets[i] = histogram.buckets[i].Load()
		}
		snap.count = histogram.count.Load()
		snap.sumNanos = histogram.sumNanos.Load()
		out.histograms[key] = snap
	}
	return out
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusRecorder) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.status = status
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

// Unwrap lets http.ResponseController reach optional interfaces on the
// underlying writer without this package reimplementing every ResponseWriter
// extension.
func (w *statusRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func statusLabel(status int) string {
	return strconv.Itoa(status)
}
