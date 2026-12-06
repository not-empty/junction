// Package observability exports the service's Prometheus metrics (/metrics)
// on a port of their own and its OpenTelemetry traces over OTLP. Both are off
// unless configured: METRICS_ADDR for the metrics, OTEL_EXPORTER_OTLP_ENDPOINT
// for the traces. Setup turns on whichever is configured.
//
// The metric names follow the common Prometheus and OpenTelemetry conventions
// (process_*, go_*, http_server_*, go_sql_*, db_client_*), so dashboards built
// for them work unchanged. Next to the time of each request, job and message
// they export the share of it spent waiting on the database, which is what
// tells the code's cost from the database's.
package observability

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"go.opentelemetry.io/otel/trace"
)

// Latency buckets, in seconds. A percentile is interpolated inside a bucket,
// so they stay close from 0.1ms, where the code alone answers, to 500ms, where
// an SLO usually sits.
var durationBuckets = []float64{
	0.0001, 0.00025, 0.0005, 0.00075, 0.001, 0.0025, 0.005, 0.0075, 0.01, 0.015,
	0.025, 0.035, 0.05, 0.075, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75, 1, 1.5,
	2.5, 5, 10,
}

type Metrics struct {
	registry *prometheus.Registry

	// HTTP
	requests   *prometheus.CounterVec
	duration   *prometheus.HistogramVec
	inFlight   prometheus.Gauge
	rejected   *prometheus.CounterVec
	slotWait   *prometheus.HistogramVec
	reqDBTime  *prometheus.HistogramVec
	reqQueries *prometheus.CounterVec

	// Database
	dbDuration *prometheus.HistogramVec
	dbErrors   *prometheus.CounterVec

	// Queue worker
	jobs         *prometheus.CounterVec
	jobDuration  *prometheus.HistogramVec
	jobDBTime    *prometheus.HistogramVec
	jobsInFlight *prometheus.GaugeVec

	// Event consumer
	messages         *prometheus.CounterVec
	messageDuration  *prometheus.HistogramVec
	messageDBTime    *prometheus.HistogramVec
	messagesInFlight *prometheus.GaugeVec
}

func New() *Metrics {
	registry := prometheus.NewRegistry()

	histogram := func(name, help string, labels ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: durationBuckets}, labels)
	}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		return prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, labels)
	}

	m := &Metrics{
		registry: registry,

		requests: counter("http_server_requests_total",
			"HTTP requests answered, by method, route pattern and status code.",
			"method", "route", "code"),
		duration: histogram("http_server_request_duration_seconds",
			"Time to answer an HTTP request, by method, route pattern and status code. Excludes the wait for an in-flight slot.",
			"method", "route", "code"),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "http_server_requests_in_flight",
			Help: "HTTP requests being answered right now.",
		}),
		rejected: counter("http_server_requests_rejected_total",
			"HTTP requests refused with 503 by the in-flight limit before reaching a route (not in http_server_requests_total).",
			"method"),
		slotWait: histogram("http_server_in_flight_wait_seconds",
			"Time a request that found every in-flight slot taken waited, by outcome (admitted or rejected).",
			"outcome"),
		reqDBTime: histogram("http_server_db_duration_seconds",
			"Time an HTTP request spent waiting on the database (pool wait included), by method, route pattern and status code.",
			"method", "route", "code"),
		reqQueries: counter("http_server_db_queries_total",
			"Database round trips made by HTTP requests, by method, route pattern and status code.",
			"method", "route", "code"),

		dbDuration: histogram("db_client_operation_duration_seconds",
			"Time of one database round trip, pool wait and row reading included, by operation and table.",
			"operation", "table"),
		dbErrors: counter("db_client_operation_errors_total",
			"Database round trips that failed (a missing row is not a failure), by operation and table.",
			"operation", "table"),

		jobs: counter("queue_jobs_total",
			"Jobs processed, by queue and outcome (ok, discarded, failed).",
			"queue", "outcome"),
		jobDuration: histogram("queue_job_duration_seconds",
			"Time to process a job, by queue and outcome.",
			"queue", "outcome"),
		jobDBTime: histogram("queue_job_db_duration_seconds",
			"Time a job spent waiting on the database, by queue and outcome.",
			"queue", "outcome"),
		jobsInFlight: gauge("queue_jobs_in_flight",
			"Jobs being processed right now, by queue.",
			"queue"),

		messages: counter("event_messages_total",
			"Event messages handled, by topic and outcome (ok, discarded, failed). A retry counts again.",
			"topic", "outcome"),
		messageDuration: histogram("event_message_duration_seconds",
			"Time to handle an event message, by topic and outcome.",
			"topic", "outcome"),
		messageDBTime: histogram("event_message_db_duration_seconds",
			"Time handling an event message spent waiting on the database, by topic and outcome.",
			"topic", "outcome"),
		messagesInFlight: gauge("event_messages_in_flight",
			"Event messages being handled right now, by topic.",
			"topic"),
	}

	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.requests, m.duration, m.inFlight, m.rejected, m.slotWait, m.reqDBTime, m.reqQueries,
		m.dbDuration, m.dbErrors,
		m.jobs, m.jobDuration, m.jobDBTime, m.jobsInFlight,
		m.messages, m.messageDuration, m.messageDBTime, m.messagesInFlight,
	)

	return m
}

// RegisterDB exports the connection pool of the database.
func (m *Metrics) RegisterDB(name string, db DBStatsProvider) {
	m.registry.MustRegister(newDBCollector(name, db))
}

// observe records a value and, when ctx carries a sampled span, its trace ID
// as an exemplar: a dashboard can then open the trace behind a slow bucket.
func observe(ctx context.Context, observer prometheus.Observer, value float64) {
	spanCtx := trace.SpanContextFromContext(ctx)

	if spanCtx.IsSampled() {
		if exemplar, ok := observer.(prometheus.ExemplarObserver); ok {
			exemplar.ObserveWithExemplar(value, prometheus.Labels{"trace_id": spanCtx.TraceID().String()})
			return
		}
	}

	observer.Observe(value)
}
