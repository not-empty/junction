package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockingHandler holds every request until release is closed.
func blockingHandler(started *sync.WaitGroup, release chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Done()
		<-release
		w.WriteHeader(http.StatusOK)
	})
}

// fill takes every slot of the handler with requests held by blockingHandler.
func fill(t *testing.T, handler http.Handler, n int, started *sync.WaitGroup) *sync.WaitGroup {
	t.Helper()

	var done sync.WaitGroup
	started.Add(n)
	done.Add(n)

	for i := 0; i < n; i++ {
		go func() {
			defer done.Done()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/items", nil))
		}()
	}

	started.Wait()
	return &done
}

func TestInFlightLimitRefusesWhenEverySlotStaysTaken(t *testing.T) {
	var started sync.WaitGroup
	release := make(chan struct{})
	var rejected atomic.Int32

	handler := NewInFlightLimitMiddleware(InFlightLimit{
		MaxInFlight: 2,
		Wait:        20 * time.Millisecond,
		OnReject:    func(r *http.Request) { rejected.Add(1) },
	})(blockingHandler(&started, release))

	done := fill(t, handler, 2, &started)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/items", nil))

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want \"1\"", got)
	}
	if rejected.Load() != 1 {
		t.Errorf("OnReject called %d times, want 1", rejected.Load())
	}

	close(release)
	done.Wait()
}

func TestInFlightLimitLetsARequestInWhenASlotFrees(t *testing.T) {
	var started sync.WaitGroup
	release := make(chan struct{})

	handler := NewInFlightLimitMiddleware(InFlightLimit{MaxInFlight: 1, Wait: 2 * time.Second})(blockingHandler(&started, release))

	done := fill(t, handler, 1, &started)

	go func() {
		time.Sleep(20 * time.Millisecond)
		close(release)
	}()

	started.Add(1)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/items", nil))

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 once the slot freed", w.Code)
	}

	done.Wait()
}

func TestInFlightLimitNeverHoldsTheHealthCheck(t *testing.T) {
	var started sync.WaitGroup
	release := make(chan struct{})
	health := false

	mux := http.NewServeMux()
	mux.Handle("GET /items", blockingHandler(&started, release))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		health = true
		w.WriteHeader(http.StatusOK)
	})

	handler := NewInFlightLimitMiddleware(InFlightLimit{MaxInFlight: 1, Wait: time.Hour})(mux)
	done := fill(t, handler, 1, &started)

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))

	if w.Code != http.StatusOK || !health {
		t.Errorf("health answered %d (ran: %v), want 200 with every slot taken", w.Code, health)
	}

	close(release)
	done.Wait()
}

func TestInFlightLimitStopsWaitingForACanceledRequest(t *testing.T) {
	var started sync.WaitGroup
	release := make(chan struct{})

	handler := NewInFlightLimitMiddleware(InFlightLimit{MaxInFlight: 1, Wait: time.Hour})(blockingHandler(&started, release))
	done := fill(t, handler, 1, &started)

	ctx, cancel := contextWithCancel()
	cancel()

	start := time.Now()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/items", nil).WithContext(ctx))

	if w.Code != http.StatusServiceUnavailable || time.Since(start) > time.Second {
		t.Errorf("status = %d after %v, want a quick 503", w.Code, time.Since(start))
	}

	close(release)
	done.Wait()
}

func TestInFlightLimitReleasesTheSlotAfterAPanic(t *testing.T) {
	handler := NewInFlightLimitMiddleware(InFlightLimit{MaxInFlight: 1, Wait: 10 * time.Millisecond})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/panic" {
				panic("boom")
			}
			w.WriteHeader(http.StatusOK)
		}),
	)

	func() {
		defer func() { recover() }()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	}()

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ok", nil))

	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200: the panic kept its slot", w.Code)
	}
}

func TestNoInFlightLimitByDefault(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	handler := NewInFlightLimitMiddleware(InFlightLimit{})(next)

	if handler == nil {
		t.Fatal("nil handler")
	}

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/items", nil))
	if w.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", w.Code)
	}
}

func contextWithCancel() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}
