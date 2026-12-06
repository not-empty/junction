package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/not-empty/junction/platform/apperror"
	"github.com/not-empty/junction/platform/database"
	"github.com/not-empty/junction/platform/event"
	"github.com/not-empty/junction/platform/queue"
	"github.com/not-empty/omniq-go/src/omniq"
)

// The platform packages hold tracers taken from the global provider at init,
// and the global delegates to the first provider set: one recorder serves
// every test, each reading the spans it ended.
var (
	recorderOnce sync.Once
	recorder     *tracetest.SpanRecorder
)

func spanRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()

	recorderOnce.Do(func() {
		recorder = tracetest.NewSpanRecorder()
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
		otel.SetTextMapPropagator(propagation.TraceContext{})
	})

	recorder.Reset()

	return recorder
}

func spansByName(r *tracetest.SpanRecorder) map[string]sdktrace.ReadOnlySpan {
	spans := map[string]sdktrace.ReadOnlySpan{}
	for _, span := range r.Ended() {
		spans[span.Name()] = span
	}

	return spans
}

func attr(span sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.Emit()
		}
	}

	return ""
}

const parentTraceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func TestHTTPRequestTraceAndDatabaseTime(t *testing.T) {
	spans := spanRecorder(t)

	pool, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	db := database.NewFromPool(pool)
	m := New()
	db.SetObserver(m)

	mock.ExpectQuery("SELECT id FROM product").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("a"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /product/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, err := database.QueryOne(r.Context(), db, func(s database.Scanner) (string, error) {
			var id string
			return id, s.Scan(&id)
		}, "SELECT id FROM product WHERE id = ?", r.PathValue("id"))
		if err != nil {
			t.Error(err)
		}
	})

	handler := TraceMiddleware(m.Middleware(mux))

	req := httptest.NewRequest(http.MethodGet, "/product/01A", nil)
	req.Header.Set("traceparent", parentTraceparent)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	ended := spansByName(spans)
	server, ok := ended["GET /product/{id}"]
	if !ok {
		t.Fatalf("no server span named after the route; got %v", ended)
	}
	query, ok := ended["SELECT product"]
	if !ok {
		t.Fatalf("no database span; got %v", ended)
	}

	if got := server.SpanContext().TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("server span trace = %s, want the caller's", got)
	}
	if query.Parent().SpanID() != server.SpanContext().SpanID() {
		t.Error("database span is not a child of the server span")
	}
	if got := attr(server, "http.route"); got != "/product/{id}" {
		t.Errorf("http.route = %q", got)
	}
	if got := attr(server, "http.response.status_code"); got != "200" {
		t.Errorf("http.response.status_code = %q", got)
	}
	if got := attr(query, "db.query.text"); got != "SELECT id FROM product WHERE id = ?" {
		t.Errorf("db.query.text = %q", got)
	}

	labels := []string{http.MethodGet, "/product/{id}", "200"}
	if got := testutil.ToFloat64(m.reqQueries.WithLabelValues(labels...)); got != 1 {
		t.Errorf("http_server_db_queries_total = %v, want 1", got)
	}
	if got := testutil.CollectAndCount(m.reqDBTime); got != 1 {
		t.Errorf("http_server_db_duration_seconds series = %d, want 1", got)
	}
	if got := testutil.CollectAndCount(m.dbDuration); got != 1 {
		t.Errorf("db_client_operation_duration_seconds series = %d, want 1", got)
	}
}

func TestNameSpanWithoutMetrics(t *testing.T) {
	spans := spanRecorder(t)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /product/add", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})

	TraceMiddleware(NameSpan(mux)).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/product/add", nil))

	server, ok := spansByName(spans)["POST /product/add"]
	if !ok {
		t.Fatal("span not named after the route")
	}
	if server.Status().Code.String() != "Error" {
		t.Errorf("status = %v, want Error for a 500", server.Status())
	}
}

func TestQueueJobs(t *testing.T) {
	spans := spanRecorder(t)
	m := New()
	telemetry := &Telemetry{Metrics: m}

	run := func(payload string, err error) {
		handler := queue.OmniqHandler(func(ctx context.Context, job queue.Job) error {
			return err
		}, time.Second, telemetry.QueueObserver())

		defer func() { recover() }()

		handler(omniq.JobCtx{Queue: "product.create", JobID: "j1", PayloadRaw: payload})
	}

	run(`{"name":"x","traceparent":"`+parentTraceparent+`"}`, nil)
	run(`{}`, apperror.New(apperror.Validation, "bad"))
	run(`{}`, apperror.New(apperror.Unavailable, "busy"))

	for outcome, want := range map[string]float64{queue.OutcomeOK: 1, queue.OutcomeDiscarded: 1, queue.OutcomeFailed: 1} {
		if got := testutil.ToFloat64(m.jobs.WithLabelValues("product.create", outcome)); got != want {
			t.Errorf("queue_jobs_total{outcome=%s} = %v, want %v", outcome, got, want)
		}
	}

	if got := testutil.ToFloat64(m.jobsInFlight.WithLabelValues("product.create")); got != 0 {
		t.Errorf("queue_jobs_in_flight = %v, want 0", got)
	}

	ended := spans.Ended()
	if len(ended) != 3 {
		t.Fatalf("%d spans, want 3", len(ended))
	}
	if got := ended[0].SpanContext().TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("job span trace = %s, want the publisher's (payload traceparent)", got)
	}
}

func TestEventMessages(t *testing.T) {
	spans := spanRecorder(t)
	m := New()
	telemetry := &Telemetry{Metrics: m}

	registry := event.Registry{}
	registry.Register("product.registered", func(ctx context.Context, msg event.Message) error { return nil })

	dispatch := event.Dispatcher(registry, time.Second, telemetry.EventObserver())

	err := dispatch(context.Background(), event.Message{
		Topic:   "product.registered",
		Headers: map[string]string{"traceparent": parentTraceparent},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := testutil.ToFloat64(m.messages.WithLabelValues("product.registered", event.OutcomeOK)); got != 1 {
		t.Errorf("event_messages_total{outcome=ok} = %v, want 1", got)
	}

	span, ok := spansByName(spans)["process product.registered"]
	if !ok {
		t.Fatal("no consumer span")
	}
	if got := span.SpanContext().TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("message span trace = %s, want the producer's (header traceparent)", got)
	}
}

func TestLogHandlerAddsTheTrace(t *testing.T) {
	spanRecorder(t)

	var buf bytes.Buffer
	logger := slog.New(LogHandler(slog.NewJSONHandler(&buf, nil)))

	ctx, span := tracer.Start(context.Background(), "op")
	logger.InfoContext(ctx, "inside")
	span.End()
	logger.Info("outside")

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))

	var inside, outside map[string]any
	json.Unmarshal(lines[0], &inside)
	json.Unmarshal(lines[1], &outside)

	if inside["trace_id"] != span.SpanContext().TraceID().String() || inside["span_id"] == nil {
		t.Errorf("record inside a span = %v, want its trace_id and span_id", inside)
	}
	if _, ok := outside["trace_id"]; ok {
		t.Errorf("record outside a span = %v, want no trace_id", outside)
	}
}

func TestTelemetryOffWiresNothing(t *testing.T) {
	telemetry := &Telemetry{}

	if telemetry.OuterMiddleware() != nil || telemetry.InnerMiddleware() != nil ||
		telemetry.OnReject() != nil || telemetry.OnWait() != nil ||
		telemetry.QueueObserver() != nil || telemetry.EventObserver() != nil {
		t.Error("telemetry with nothing configured must wire nothing")
	}
}
