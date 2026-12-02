package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/not-empty/junction/platform/apperror"
)

func TestResponseErrorUnavailableSendsRetryAfter(t *testing.T) {
	cases := []struct {
		name       string
		retryAfter time.Duration
		want       string
	}{
		{name: "whole seconds", retryAfter: 2 * time.Second, want: "2"},
		{name: "rounded up", retryAfter: 1500 * time.Millisecond, want: "2"},
		{name: "unset sends no header", want: ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()

			ResponseError(w, &apperror.Error{Kind: apperror.Unavailable, Message: "service unavailable", RetryAfter: c.retryAfter})

			if w.Code != http.StatusServiceUnavailable {
				t.Errorf("status = %d, want 503", w.Code)
			}
			if got := w.Header().Get("Retry-After"); got != c.want {
				t.Errorf("Retry-After = %q, want %q", got, c.want)
			}
		})
	}
}
