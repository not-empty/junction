package apperror

import "time"

type Kind int

const (
	_ Kind = iota
	BadRequest
	Validation
	Unauthorized
	Forbidden
	NotFound
	Conflict
	PayloadTooLarge
	// The server is busy: answered as 503, with Retry-After when RetryAfter is
	// set. Unlike the other kinds, trying again later may succeed.
	Unavailable
)

type Error struct {
	Kind    Kind
	Message string
	Fields  map[string]string
	// Optional: sent as the Retry-After header (whole seconds, rounded up).
	RetryAfter time.Duration
}

func New(kind Kind, message string) *Error {
	return &Error{Kind: kind, Message: message}
}

func (e *Error) Error() string {
	return e.Message
}

// Temporary answers whether trying again later may succeed. The worker and
// the event consumer retry these instead of discarding them.
func (e *Error) Temporary() bool {
	return e.Kind == Unavailable
}
