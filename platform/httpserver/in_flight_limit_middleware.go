package httpserver

import (
	"net/http"
	"time"

	"github.com/not-empty/junction/platform/apperror"
	"github.com/not-empty/junction/platform/httpx"
)

// DefaultInFlightWait is how long a request waits for a free slot when the
// limit sets no wait: enough to absorb a burst of a few milliseconds.
const DefaultInFlightWait = 100 * time.Millisecond

// inFlightRetryAfter is the Retry-After of a refused request: a slot frees in
// milliseconds, so the client may try again soon.
const inFlightRetryAfter = time.Second

// InFlightLimit caps the requests being answered at the same time.
// MaxInFlight 0 means no limit.
type InFlightLimit struct {
	MaxInFlight int
	Wait        time.Duration
	// Optional: told about every refused request (e.g. Metrics.CountRejected).
	OnReject func(r *http.Request)
	// Optional: told how long a request that found every slot taken waited,
	// and whether it got one (e.g. observability.InFlightWaitHook). The
	// requests that found a free slot at once never wait and are not reported.
	OnWait func(r *http.Request, waited time.Duration, admitted bool)
}

// NewInFlightLimitMiddleware refuses with 503 and Retry-After a request that
// finds every slot taken for the whole wait, instead of letting it queue.
// Above its capacity the API would otherwise take every request, answer all of
// them slowly and pile up goroutines and database connections until it
// collapses; refusing the excess keeps the accepted ones fast.
//
// It must run after the CORS middleware, so the refusal carries the CORS
// headers (without them the browser hides the 503 from the front) and the
// preflight, answered there, never takes a slot. GET /health never waits
// either: the load balancer must not drop a busy task for a failed check.
func NewInFlightLimitMiddleware(limit InFlightLimit) Middleware {
	if limit.MaxInFlight <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}

	wait := limit.Wait
	if wait <= 0 {
		wait = DefaultInFlightWait
	}

	slots := make(chan struct{}, limit.MaxInFlight)

	refuse := func(w http.ResponseWriter, r *http.Request) {
		if limit.OnReject != nil {
			limit.OnReject(r)
		}

		httpx.ResponseError(w, &apperror.Error{
			Kind:       apperror.Unavailable,
			Message:    "service unavailable",
			RetryAfter: inFlightRetryAfter,
		})
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/health" {
				next.ServeHTTP(w, r)
				return
			}

			select {
			case slots <- struct{}{}:
			default:
				start := time.Now()
				admitted := waitForSlot(r, slots, wait)

				if limit.OnWait != nil {
					limit.OnWait(r, time.Since(start), admitted)
				}

				if !admitted {
					refuse(w, r)
					return
				}
			}

			defer func() { <-slots }()

			next.ServeHTTP(w, r)
		})
	}
}

// waitForSlot answers whether a slot freed within the wait. A request whose
// client gave up stops waiting too.
func waitForSlot(r *http.Request, slots chan struct{}, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case slots <- struct{}{}:
		return true
	case <-timer.C:
		return false
	case <-r.Context().Done():
		return false
	}
}
