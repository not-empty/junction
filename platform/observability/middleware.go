package observability

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// unmatchedRoute labels the requests no pattern matched (404/405), so a scan
// of random paths does not create one series per path.
const unmatchedRoute = "unmatched"

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(statusCode int) {
	if s.status == 0 {
		s.status = statusCode
	}

	s.ResponseWriter.WriteHeader(statusCode)
}

func (s *statusRecorder) Write(content []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}

	return s.ResponseWriter.Write(content)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// Middleware measures every request, and the time it spent on the database.
// It must be the innermost middleware, right around the ServeMux: the mux
// writes the matched pattern into the *http.Request it receives, and only this
// one sees that same request. It also names the request's span after the
// pattern, so NameSpan is not needed next to it.
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}

		ctx, timer := withDBTimer(r.Context())
		r = r.WithContext(ctx)

		m.inFlight.Inc()

		defer func() {
			m.inFlight.Dec()

			status := recorder.status
			rec := recover()
			if rec != nil {
				// RecoverMiddleware, outside, answers 500.
				status = http.StatusInternalServerError
			}

			if status == 0 {
				status = http.StatusOK
			}

			nameSpan(r)

			labels := []string{methodOf(r), routeOf(r), strconv.Itoa(status)}
			m.requests.WithLabelValues(labels...).Inc()
			observe(r.Context(), m.duration.WithLabelValues(labels...), time.Since(start).Seconds())

			dbTime, queries := timer.read()
			observe(r.Context(), m.reqDBTime.WithLabelValues(labels...), dbTime.Seconds())
			m.reqQueries.WithLabelValues(labels...).Add(float64(queries))

			if rec != nil {
				panic(rec)
			}
		}()

		next.ServeHTTP(recorder, r)
	})
}

// NameSpan names the request's span after the route pattern when there are
// traces but no metrics. Innermost, for the same reason as Middleware.
func NameSpan(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer nameSpan(r)

		next.ServeHTTP(w, r)
	})
}

// nameSpan turns the span TraceMiddleware started ("GET") into "GET
// /product/{id}", once the mux has matched the pattern.
func nameSpan(r *http.Request) {
	span := trace.SpanFromContext(r.Context())
	if !span.IsRecording() || r.Pattern == "" {
		return
	}

	route := routeOf(r)
	span.SetName(methodOf(r) + " " + route)
	span.SetAttributes(attribute.String("http.route", route))
}

// CountRejected counts a request the in-flight limit refused. It never reaches
// the mux, so Middleware does not see it.
func (m *Metrics) CountRejected(r *http.Request) {
	m.rejected.WithLabelValues(methodOf(r)).Inc()
}

// otherMethod labels the requests whose method is not one of the known ones.
const otherMethod = "other"

// methodOf answers the method for the method label. net/http accepts any
// token as a method, so only the methods an API serves keep their own label
// and the rest (CONNECT, TRACE and arbitrary tokens) share otherMethod: a
// client sending random methods cannot create one series per method.
func methodOf(r *http.Request) string {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return r.Method
	default:
		return otherMethod
	}
}

// routeOf answers the path of the matched pattern ("/item/{id}"): the method
// goes in its own label.
func routeOf(r *http.Request) string {
	if r.Pattern == "" {
		return unmatchedRoute
	}

	_, path, found := strings.Cut(r.Pattern, " ")
	if !found {
		return r.Pattern
	}

	return path
}
