package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestParseOperation(t *testing.T) {
	cases := []struct {
		query string
		want  Operation
	}{
		{"SELECT id FROM product WHERE id = ?", Operation{"SELECT", "product"}},
		{"  select id\n\tfrom `order_item` where id = ?", Operation{"SELECT", "order_item"}},
		{"INSERT INTO product (id, name) VALUES (?, ?)", Operation{"INSERT", "product"}},
		{`INSERT INTO "product"(id) VALUES ($1)`, Operation{"INSERT", "product"}},
		{"UPDATE product SET name = ? WHERE id = ?", Operation{"UPDATE", "product"}},
		{"DELETE FROM product WHERE id = ?", Operation{"DELETE", "product"}},
		{"SELECT 1", Operation{"SELECT", ""}},
		{"WITH x AS (SELECT 1) SELECT * FROM x", Operation{"WITH", ""}},
		{"", Operation{"UNKNOWN", ""}},
	}

	for _, c := range cases {
		if got := parseOperation(c.query); got != c.want {
			t.Errorf("parseOperation(%q) = %+v, want %+v", c.query, got, c.want)
		}
	}
}

type observed struct {
	op  Operation
	err error
}

type recordingObserver struct{ calls []observed }

func (r *recordingObserver) ObserveQuery(_ context.Context, op Operation, elapsed time.Duration, err error) {
	if elapsed < 0 {
		panic("elapsed must not be negative")
	}

	r.calls = append(r.calls, observed{op, err})
}

func newObservedDB(t *testing.T) (*DB, sqlmock.Sqlmock, *recordingObserver) {
	t.Helper()

	pool, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })

	db := NewFromPool(pool)
	observer := &recordingObserver{}
	db.SetObserver(observer)

	return db, mock, observer
}

func TestObserverSeesEveryRoundTrip(t *testing.T) {
	db, mock, observer := newObservedDB(t)
	ctx := context.Background()

	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO product").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectQuery("SELECT id FROM product").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("a").AddRow("b"))
	mock.ExpectQuery("SELECT id FROM product").WillReturnRows(sqlmock.NewRows([]string{"id"}))

	scan := func(s Scanner) (string, error) {
		var id string
		err := s.Scan(&id)
		return id, err
	}

	err := db.WithTx(ctx, func(ctx context.Context) error {
		_, err := Exec(ctx, db, "INSERT INTO product (id) VALUES (?)", "x")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := QueryMany(ctx, db, scan, "SELECT id FROM product"); err != nil {
		t.Fatal(err)
	}

	_, err = QueryOne(ctx, db, scan, "SELECT id FROM product WHERE id = ?", "missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}

	want := []observed{
		{Operation{"BEGIN", ""}, nil},
		{Operation{"INSERT", "product"}, nil},
		{Operation{"COMMIT", ""}, nil},
		{Operation{"SELECT", "product"}, nil},
		{Operation{"SELECT", "product"}, ErrNotFound},
	}

	if len(observer.calls) != len(want) {
		t.Fatalf("observed %d round trips, want %d: %+v", len(observer.calls), len(want), observer.calls)
	}

	for i, w := range want {
		got := observer.calls[i]
		if got.op != w.op || !errors.Is(got.err, w.err) || (w.err == nil && got.err != nil) {
			t.Errorf("round trip %d = %+v, want %+v", i, got, w)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestObserverSeesTheFailure(t *testing.T) {
	db, mock, observer := newObservedDB(t)
	failure := errors.New("connection reset")

	mock.ExpectExec("UPDATE product").WillReturnError(failure)

	_, err := Exec(context.Background(), db, "UPDATE product SET name = ? WHERE id = ?", "n", "x")
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v, want %v", err, failure)
	}

	if len(observer.calls) != 1 || !errors.Is(observer.calls[0].err, failure) {
		t.Errorf("observed %+v, want one failed UPDATE", observer.calls)
	}
}
