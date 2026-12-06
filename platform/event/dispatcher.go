package event

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/not-empty/junction/platform/apperror"
)

// How handling a message ended, for metrics.
const (
	OutcomeOK        = "ok"
	OutcomeDiscarded = "discarded" // permanent error: committed without a retry
	OutcomeFailed    = "failed"    // returned to the subscriber, which retries it
)

// Observer is told about every message a handler took. observability.EventObserver
// implements it.
type Observer interface {
	// StartMessage returns the context the handler runs in, so the observer
	// can count what happens inside it, such as time spent on the database.
	StartMessage(ctx context.Context, topic string) context.Context
	FinishMessage(ctx context.Context, topic string, elapsed time.Duration, outcome string)
}

var tracer = otel.Tracer("github.com/not-empty/junction/platform/event")

// Dispatcher routes a message to its topic's handler under a timeout. The
// trace continues from the message headers (traceparent), so a request that
// published the event and the handler that consumed it share one trace.
// observer may be nil.
func Dispatcher(registry Registry, timeout time.Duration, observer Observer) Handler {
	return func(ctx context.Context, msg Message) (err error) {
		handler, ok := registry[msg.Topic]
		if !ok {
			slog.WarnContext(ctx, "event without handler", "topic", msg.Topic)
			return nil
		}

		start := time.Now()

		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()

		ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(msg.Headers))
		ctx, span := tracer.Start(ctx, "process "+msg.Topic,
			trace.WithSpanKind(trace.SpanKindConsumer),
			trace.WithAttributes(
				attribute.String("messaging.system", "kafka"),
				attribute.String("messaging.operation.type", "process"),
				attribute.String("messaging.destination.name", msg.Topic),
				attribute.String("messaging.kafka.message.key", msg.Key),
			))

		if observer != nil {
			ctx = observer.StartMessage(ctx, msg.Topic)
		}

		outcome := OutcomeFailed

		defer func() {
			span.SetAttributes(attribute.String("junction.outcome", outcome))
			span.End()

			if observer != nil {
				observer.FinishMessage(ctx, msg.Topic, time.Since(start), outcome)
			}
		}()

		err = handler(ctx, msg)
		if err == nil {
			outcome = OutcomeOK
			return nil
		}

		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())

		var appErr *apperror.Error
		if errors.As(err, &appErr) && !appErr.Temporary() {
			outcome = OutcomeDiscarded
			slog.WarnContext(ctx, "event discarded", "topic", msg.Topic, "key", msg.Key, "error", err)
			return nil
		}

		return err
	}
}
