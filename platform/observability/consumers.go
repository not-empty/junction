package observability

import (
	"context"
	"time"

	"github.com/not-empty/junction/platform/event"
	"github.com/not-empty/junction/platform/queue"
)

type queueObserver struct{ m *Metrics }

func (o queueObserver) StartJob(ctx context.Context, name string) context.Context {
	o.m.jobsInFlight.WithLabelValues(name).Inc()

	ctx, _ = withDBTimer(ctx)

	return ctx
}

func (o queueObserver) FinishJob(ctx context.Context, name string, elapsed time.Duration, outcome string) {
	o.m.jobsInFlight.WithLabelValues(name).Dec()
	o.m.jobs.WithLabelValues(name, outcome).Inc()
	observe(ctx, o.m.jobDuration.WithLabelValues(name, outcome), elapsed.Seconds())

	if timer, ok := ctx.Value(dbTimerKey{}).(*dbTimer); ok {
		dbTime, _ := timer.read()
		observe(ctx, o.m.jobDBTime.WithLabelValues(name, outcome), dbTime.Seconds())
	}
}

type eventObserver struct{ m *Metrics }

func (o eventObserver) StartMessage(ctx context.Context, topic string) context.Context {
	o.m.messagesInFlight.WithLabelValues(topic).Inc()

	ctx, _ = withDBTimer(ctx)

	return ctx
}

func (o eventObserver) FinishMessage(ctx context.Context, topic string, elapsed time.Duration, outcome string) {
	o.m.messagesInFlight.WithLabelValues(topic).Dec()
	o.m.messages.WithLabelValues(topic, outcome).Inc()
	observe(ctx, o.m.messageDuration.WithLabelValues(topic, outcome), elapsed.Seconds())

	if timer, ok := ctx.Value(dbTimerKey{}).(*dbTimer); ok {
		dbTime, _ := timer.read()
		observe(ctx, o.m.messageDBTime.WithLabelValues(topic, outcome), dbTime.Seconds())
	}
}

var (
	_ queue.Observer = queueObserver{}
	_ event.Observer = eventObserver{}
)
