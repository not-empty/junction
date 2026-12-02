package observability

import (
	"net/http"
	"strconv"
	"strings"
	"time"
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

// Middleware measures every request. It must be the innermost middleware,
// right around the ServeMux: the mux writes the matched pattern into the
// *http.Request it receives, and only this one sees that same request.
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}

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

			labels := []string{methodOf(r), routeOf(r), strconv.Itoa(status)}
			m.requests.WithLabelValues(labels...).Inc()
			m.duration.WithLabelValues(labels...).Observe(time.Since(start).Seconds())

			if rec != nil {
				panic(rec)
			}
		}()

		next.ServeHTTP(recorder, r)
	})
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
