package observability

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/not-empty/junction/platform/database"
)

// dbTimer adds up the database round trips of one request, job or message.
// Atomic: a handler may query from several goroutines.
type dbTimer struct {
	nanos   atomic.Int64
	queries atomic.Int64
}

type dbTimerKey struct{}

func withDBTimer(ctx context.Context) (context.Context, *dbTimer) {
	timer := &dbTimer{}

	return context.WithValue(ctx, dbTimerKey{}, timer), timer
}

func (t *dbTimer) read() (time.Duration, int64) {
	return time.Duration(t.nanos.Load()), t.queries.Load()
}

// ObserveQuery implements database.Observer: it measures the round trip and
// adds it to the request, job or message it belongs to.
func (m *Metrics) ObserveQuery(ctx context.Context, op database.Operation, elapsed time.Duration, err error) {
	observe(ctx, m.dbDuration.WithLabelValues(op.Name, op.Table), elapsed.Seconds())

	if err != nil && !errors.Is(err, database.ErrNotFound) {
		m.dbErrors.WithLabelValues(op.Name, op.Table).Inc()
	}

	if timer, ok := ctx.Value(dbTimerKey{}).(*dbTimer); ok {
		timer.nanos.Add(int64(elapsed))
		timer.queries.Add(1)
	}
}
