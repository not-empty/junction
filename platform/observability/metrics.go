// Package observability exports the API's metrics: Prometheus (/metrics),
// pprof (/debug/pprof/) and expvar (/debug/vars), on a port of their own,
// apart from the API. It is off unless METRICS_ADDR is set.
//
// The metric names follow the common Prometheus conventions (process_*, go_*,
// http_server_*, go_sql_*), so dashboards and load test reports built for
// them work unchanged. metrics.md shows what they answered under load.
package observability

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Latency buckets, in seconds. The p95 the report reads is interpolated inside
// a bucket, so they stay close where the SLO usually sits (100-500ms): a gap
// from 100 to 250ms turned a 130ms p95 into ~200ms.
var durationBuckets = []float64{
	0.0005, 0.001, 0.0025, 0.005, 0.0075, 0.01, 0.015, 0.025, 0.035, 0.05, 0.075,
	0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75, 1, 1.5, 2.5, 5, 10,
}

type Metrics struct {
	registry *prometheus.Registry

	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inFlight prometheus.Gauge
	rejected *prometheus.CounterVec
}

func New() *Metrics {
	registry := prometheus.NewRegistry()

	m := &Metrics{
		registry: registry,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_server_requests_total",
			Help: "HTTP requests answered, by method, route pattern and status code.",
		}, []string{"method", "route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_server_request_duration_seconds",
			Help:    "Time to answer an HTTP request, by method, route pattern and status code.",
			Buckets: durationBuckets,
		}, []string{"method", "route", "code"}),
		inFlight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "http_server_requests_in_flight",
			Help: "HTTP requests being answered right now.",
		}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_server_requests_rejected_total",
			Help: "HTTP requests refused with 503 by the in-flight limit before reaching a route (not in http_server_requests_total).",
		}, []string{"method"}),
	}

	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.requests,
		m.duration,
		m.inFlight,
		m.rejected,
	)

	return m
}

// RegisterDB exports the connection pool of the database.
func (m *Metrics) RegisterDB(name string, db DBStatsProvider) {
	m.registry.MustRegister(newDBCollector(name, db))
}

// CountRejected counts a request the in-flight limit refused. It never reaches
// the mux, so Middleware does not see it.
func (m *Metrics) CountRejected(r *http.Request) {
	m.rejected.WithLabelValues(r.Method).Inc()
}
