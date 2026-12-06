package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/not-empty/junction/platform/apperror"
	"github.com/not-empty/omniq-go/src/omniq"
)

// How a job ended, for metrics.
const (
	OutcomeOK        = "ok"
	OutcomeDiscarded = "discarded" // permanent error: not retried
	OutcomeFailed    = "failed"    // handed back to omniq for a retry
)

// Observer is told about every job. observability.QueueObserver implements it.
type Observer interface {
	// StartJob returns the context the job runs in, so the observer can count
	// what happens inside it, such as time spent on the database.
	StartJob(ctx context.Context, queue string) context.Context
	FinishJob(ctx context.Context, queue string, elapsed time.Duration, outcome string)
}

var tracer = otel.Tracer("github.com/not-empty/junction/platform/queue")

// OmniqHandler runs a job under a timeout. A permanent application error
// discards the job; any other error panics, which hands it back to omniq for
// a retry. observer may be nil.
func OmniqHandler(handler Handler, timeout time.Duration, observer Observer) omniq.ConsumeHandler {
	return func(jobCtx omniq.JobCtx) {
		start := time.Now()
		payload := []byte(jobCtx.PayloadRaw)

		ctx, cancel := context.WithTimeout(extractTrace(context.Background(), payload), timeout)
		defer cancel()

		ctx, span := tracer.Start(ctx, "process "+jobCtx.Queue,
			trace.WithSpanKind(trace.SpanKindConsumer),
			trace.WithAttributes(
				attribute.String("messaging.system", "omniq"),
				attribute.String("messaging.operation.type", "process"),
				attribute.String("messaging.destination.name", jobCtx.Queue),
				attribute.String("messaging.message.id", jobCtx.JobID),
				attribute.String("messaging.omniq.attempt", strconv.Itoa(jobCtx.Attempt)),
			))

		if observer != nil {
			ctx = observer.StartJob(ctx, jobCtx.Queue)
		}

		outcome := OutcomeFailed

		defer func() {
			span.SetAttributes(attribute.String("junction.outcome", outcome))
			span.End()

			if observer != nil {
				observer.FinishJob(ctx, jobCtx.Queue, time.Since(start), outcome)
			}
		}()

		err := handler(ctx, Job{
			ID:          jobCtx.JobID,
			Attempt:     jobCtx.Attempt,
			MaxAttempts: jobCtx.MaxAttempts,
			Payload:     payload,
		})

		if err == nil {
			outcome = OutcomeOK
			return
		}

		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())

		var appErr *apperror.Error
		if errors.As(err, &appErr) && !appErr.Temporary() {
			outcome = OutcomeDiscarded
			slog.WarnContext(ctx, "job discarded", "queue", jobCtx.Queue, "job_id", jobCtx.JobID, "error", err)
			return
		}

		panic(err)
	}
}

// extractTrace continues the trace of whoever published the job, when the
// payload is a JSON object carrying "traceparent" (and optionally
// "tracestate"): omniq jobs have no headers. The domain decoder ignores
// these fields.
func extractTrace(ctx context.Context, payload []byte) context.Context {
	if !bytes.Contains(payload, []byte(`"traceparent"`)) {
		return ctx
	}

	var carrier struct {
		Traceparent string `json:"traceparent"`
		Tracestate  string `json:"tracestate"`
	}

	if json.Unmarshal(payload, &carrier) != nil || carrier.Traceparent == "" {
		return ctx
	}

	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier{
		"traceparent": carrier.Traceparent,
		"tracestate":  carrier.Tracestate,
	})
}
