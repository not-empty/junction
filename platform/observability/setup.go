package observability

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/not-empty/junction/platform/database"
	"github.com/not-empty/junction/platform/event"
	"github.com/not-empty/junction/platform/queue"
)

type Options struct {
	// Service is the default service.name of the traces; OTEL_SERVICE_NAME
	// overrides it.
	Service string
	// MetricsAddr serves /metrics. Empty turns the metrics off.
	MetricsAddr string
	// DB, when set, gets its pool exported and every round trip measured.
	DB *database.DB
}

// Telemetry is what Setup turned on. Its methods answer nil for what is off,
// so the caller wires them without checking.
type Telemetry struct {
	Metrics *Metrics // nil without MetricsAddr
	Tracing bool     // a tracer provider exports to OTLP

	shutdown func(context.Context) error
}

// Setup turns on the metrics (opts.MetricsAddr) and the traces (the standard
// OTEL_EXPORTER_OTLP_ENDPOINT), whichever is configured. The metrics server
// runs until ctx ends; call Shutdown before exiting to flush the last spans.
func Setup(ctx context.Context, opts Options) (*Telemetry, error) {
	t := &Telemetry{}

	if tracingConfigured() {
		shutdown, err := setupTracing(ctx, opts.Service)
		if err != nil {
			return nil, err
		}

		t.Tracing = true
		t.shutdown = shutdown

		slog.SetDefault(slog.New(LogHandler(slog.Default().Handler())))
		slog.Info("tracing enabled", "service", opts.Service)
	}

	if opts.MetricsAddr != "" {
		t.Metrics = New()

		if opts.DB != nil {
			t.Metrics.RegisterDB("main", opts.DB)
			opts.DB.SetObserver(t.Metrics)
		}

		go func() {
			err := t.Metrics.Serve(ctx, opts.MetricsAddr)
			if err != nil {
				slog.Error("metrics server stopped", "error", err)
			}
		}()
	}

	return t, nil
}

// Shutdown flushes the spans still in the batch.
func (t *Telemetry) Shutdown() {
	if t.shutdown == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := t.shutdown(ctx)
	if err != nil {
		slog.Error("flushing traces", "error", err)
	}
}

// OuterMiddleware goes first, outside every other middleware.
func (t *Telemetry) OuterMiddleware() func(http.Handler) http.Handler {
	if !t.Tracing {
		return nil
	}

	return TraceMiddleware
}

// InnerMiddleware goes last, right around the mux.
func (t *Telemetry) InnerMiddleware() func(http.Handler) http.Handler {
	switch {
	case t.Metrics != nil:
		return t.Metrics.Middleware
	case t.Tracing:
		return NameSpan
	default:
		return nil
	}
}

// OnReject is httpserver.InFlightLimit.OnReject.
func (t *Telemetry) OnReject() func(*http.Request) {
	if t.Metrics == nil {
		return nil
	}

	return t.Metrics.CountRejected
}

// OnWait is httpserver.InFlightLimit.OnWait: the wait goes to a histogram and,
// as an event, to the request's span.
func (t *Telemetry) OnWait() func(*http.Request, time.Duration, bool) {
	if t.Metrics == nil && !t.Tracing {
		return nil
	}

	return func(r *http.Request, waited time.Duration, admitted bool) {
		outcome := "admitted"
		if !admitted {
			outcome = "rejected"
		}

		if t.Metrics != nil {
			observe(r.Context(), t.Metrics.slotWait.WithLabelValues(outcome), waited.Seconds())
		}

		trace.SpanFromContext(r.Context()).AddEvent("in-flight slot wait", trace.WithAttributes(
			attribute.String("outcome", outcome),
			attribute.Float64("wait_ms", float64(waited.Microseconds())/1000),
		))
	}
}

// QueueObserver is the observer of queue.OmniqHandler: nil without metrics.
func (t *Telemetry) QueueObserver() queue.Observer {
	if t.Metrics == nil {
		return nil
	}

	return queueObserver{m: t.Metrics}
}

// EventObserver is the observer of event.Dispatcher: nil without metrics.
func (t *Telemetry) EventObserver() event.Observer {
	if t.Metrics == nil {
		return nil
	}

	return eventObserver{m: t.Metrics}
}
