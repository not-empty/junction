package observability

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

type fakeDB struct{ stats sql.DBStats }

func (f fakeDB) Stats() sql.DBStats { return f.stats }

func newTestServer(m *Metrics) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /item/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /panic", func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})

	return m.Middleware(mux)
}

func TestMiddlewareLabelsByRoutePattern(t *testing.T) {
	m := New()
	handler := newTestServer(m)

	for _, path := range []string{"/item/01A", "/item/01B", "/ok", "/nothing/here"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	cases := []struct {
		route, code string
		want        float64
	}{
		{"/item/{id}", "201", 2},
		{"/ok", "200", 1},
		{unmatchedRoute, "404", 1},
	}

	for _, c := range cases {
		got := testutil.ToFloat64(m.requests.WithLabelValues(http.MethodGet, c.route, c.code))
		if got != c.want {
			t.Errorf("requests{route=%q,code=%q} = %v, want %v", c.route, c.code, got, c.want)
		}
	}

	if got := testutil.CollectAndCount(m.duration); got != 3 {
		t.Errorf("duration series = %d, want 3", got)
	}

	if got := testutil.ToFloat64(m.inFlight); got != 0 {
		t.Errorf("in flight = %v, want 0", got)
	}
}

func TestMiddlewareCountsPanicAs500AndRepanics(t *testing.T) {
	m := New()
	handler := newTestServer(m)

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the panic was swallowed; RecoverMiddleware must still see it")
			}
		}()

		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()

	if got := testutil.ToFloat64(m.requests.WithLabelValues(http.MethodGet, "/panic", "500")); got != 1 {
		t.Errorf("requests{code=500} = %v, want 1", got)
	}

	if got := testutil.ToFloat64(m.inFlight); got != 0 {
		t.Errorf("in flight = %v, want 0", got)
	}
}

func TestHandlerServesMetrics(t *testing.T) {
	m := New()
	m.RegisterDB("test", fakeDB{stats: sql.DBStats{MaxOpenConnections: 25, InUse: 3, WaitCount: 7, WaitDuration: 2 * time.Second}})
	newTestServer(m).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ok", nil))

	server := httptest.NewServer(m.Handler())
	defer server.Close()

	body := get(t, server.URL+"/metrics")
	for _, want := range []string{
		`http_server_requests_total{code="200",method="GET",route="/ok"} 1`,
		`http_server_request_duration_seconds_bucket{code="200",method="GET",route="/ok",le="+Inf"} 1`,
		`go_sql_in_use_connections{db_name="test"} 3`,
		`go_sql_max_open_connections{db_name="test"} 25`,
		`go_sql_wait_count_total{db_name="test"} 7`,
		`go_sql_wait_duration_seconds_total{db_name="test"} 2`,
		"go_goroutines",
		"process_cpu_seconds_total",
		"process_resident_memory_bytes",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics misses %q", want)
		}
	}
}

func get(t *testing.T, url string) string {
	t.Helper()

	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", url, res.StatusCode)
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	return string(body)
}

func TestCountRejectedByMethod(t *testing.T) {
	m := New()

	m.CountRejected(httptest.NewRequest(http.MethodGet, "/items", nil))
	m.CountRejected(httptest.NewRequest(http.MethodGet, "/item/1", nil))
	m.CountRejected(httptest.NewRequest(http.MethodPost, "/item/search", nil))

	if got := testutil.ToFloat64(m.rejected.WithLabelValues(http.MethodGet)); got != 2 {
		t.Errorf("rejected{method=GET} = %v, want 2", got)
	}
	if got := testutil.ToFloat64(m.rejected.WithLabelValues(http.MethodPost)); got != 1 {
		t.Errorf("rejected{method=POST} = %v, want 1", got)
	}
}

func TestCountRejectedUnknownMethodIsOther(t *testing.T) {
	m := New()

	for _, method := range []string{"FOO", "XYZ123", http.MethodTrace} {
		m.CountRejected(httptest.NewRequest(method, "/items", nil))
	}

	if got := testutil.ToFloat64(m.rejected.WithLabelValues(otherMethod)); got != 3 {
		t.Errorf("rejected{method=other} = %v, want 3", got)
	}
	if got := testutil.CollectAndCount(m.rejected); got != 1 {
		t.Errorf("rejected series = %d, want 1", got)
	}
}

func TestMiddlewareUnknownMethodIsOther(t *testing.T) {
	m := New()
	handler := newTestServer(m)

	for _, method := range []string{"FOO", "XYZ123", http.MethodConnect, http.MethodTrace} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/nothing/here", nil))
	}

	if got := testutil.ToFloat64(m.requests.WithLabelValues(otherMethod, unmatchedRoute, "404")); got != 4 {
		t.Errorf("requests{method=other,route=unmatched,code=404} = %v, want 4", got)
	}
	if got := testutil.CollectAndCount(m.requests); got != 1 {
		t.Errorf("requests series = %d, want 1", got)
	}
}

func TestMethodOfKeepsKnownMethods(t *testing.T) {
	known := []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
	}

	for _, method := range known {
		if got := methodOf(httptest.NewRequest(method, "/", nil)); got != method {
			t.Errorf("methodOf(%s) = %q, want %q", method, got, method)
		}
	}
}
