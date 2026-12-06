package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Operation describes a statement for spans and metrics: its verb and the
// table it reads or writes, never its values.
type Operation struct {
	Name  string // SELECT, INSERT, UPDATE, DELETE, BEGIN, COMMIT...
	Table string // empty when the statement names none
}

// Observer is told about every round trip to the database: queries,
// statements, BEGIN and COMMIT. The elapsed time includes the wait for a pool
// connection. observability.Metrics implements it.
type Observer interface {
	ObserveQuery(ctx context.Context, op Operation, elapsed time.Duration, err error)
}

// SetObserver must be called before the DB is used concurrently.
func (d *DB) SetObserver(observer Observer) {
	d.observer = observer
}

// The global tracer: a no-op until the observability package installs a
// provider, so the database pays nothing when tracing is off.
var tracer = otel.Tracer("github.com/not-empty/junction/platform/database")

var (
	opBegin    = Operation{Name: "BEGIN"}
	opCommit   = Operation{Name: "COMMIT"}
	operations sync.Map // query text -> Operation
)

// observe starts a span for one round trip and returns the context the
// statement runs in and the function that ends it.
func (d *DB) observe(ctx context.Context, op Operation, query string) (context.Context, func(error)) {
	start := time.Now()

	name := op.Name
	if op.Table != "" {
		name += " " + op.Table
	}

	attrs := []attribute.KeyValue{
		attribute.String("db.system.name", d.system),
		attribute.String("db.operation.name", op.Name),
	}
	if op.Table != "" {
		attrs = append(attrs, attribute.String("db.collection.name", op.Table))
	}
	if query != "" {
		// Placeholders only: the values never reach the span.
		attrs = append(attrs, attribute.String("db.query.text", query))
	}

	ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))

	return ctx, func(err error) {
		elapsed := time.Since(start)

		// A missing row is an answer, not a failure of the database.
		if err != nil && !errors.Is(err, ErrNotFound) {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}

		span.End()

		if d.observer != nil {
			d.observer.ObserveQuery(ctx, op, elapsed, err)
		}
	}
}

// operationOf reads the verb and the table of a query. Queries are constant
// strings or a few variants of one, so the result is cached by text.
func operationOf(query string) Operation {
	if cached, ok := operations.Load(query); ok {
		return cached.(Operation)
	}

	op := parseOperation(query)
	operations.Store(query, op)

	return op
}

func parseOperation(query string) Operation {
	words := strings.Fields(query)
	if len(words) == 0 {
		return Operation{Name: "UNKNOWN"}
	}

	op := Operation{Name: strings.ToUpper(words[0])}

	after := ""
	switch op.Name {
	case "SELECT", "DELETE":
		after = "FROM"
	case "INSERT", "REPLACE":
		after = "INTO"
	case "UPDATE":
		if len(words) > 1 {
			op.Table = cleanTable(words[1])
		}
		return op
	default:
		return op
	}

	for i := 1; i < len(words)-1; i++ {
		if strings.EqualFold(words[i], after) {
			op.Table = cleanTable(words[i+1])
			break
		}
	}

	return op
}

func cleanTable(word string) string {
	if index := strings.IndexByte(word, '('); index >= 0 {
		word = word[:index]
	}

	return strings.Trim(word, "`\"[];,")
}
