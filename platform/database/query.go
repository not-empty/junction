package database

import (
	"context"
	"database/sql"
)

type Scanner interface {
	Scan(dest ...any) error
}

type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func QueryOne[T any](ctx context.Context, db *DB, scan func(Scanner) (T, error), query string, args ...any) (item T, err error) {
	query = db.query(query)
	ctx, done := db.observe(ctx, operationOf(query), query)
	defer func() { done(err) }()

	item, err = scan(db.querier(ctx).QueryRowContext(ctx, query, args...))
	if err != nil {
		var zero T
		return zero, mapError(err)
	}

	return item, nil
}

// The span and the elapsed time cover reading every row, which is time spent
// waiting on the database too.
func QueryMany[T any](ctx context.Context, db *DB, scan func(Scanner) (T, error), query string, args ...any) (_ []T, err error) {
	query = db.query(query)
	ctx, done := db.observe(ctx, operationOf(query), query)
	defer func() { done(err) }()

	rows, err := db.querier(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()

	items := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, mapError(err)
		}

		items = append(items, item)
	}

	err = rows.Err()
	if err != nil {
		return nil, mapError(err)
	}

	return items, nil
}

func Insert(ctx context.Context, db *DB, query string, id string, args ...any) (string, error) {
	id, err := resolveID(id)
	if err != nil {
		return "", err
	}

	_, err = Exec(ctx, db, query, append([]any{id}, args...)...)
	if err != nil {
		return "", err
	}

	return id, nil
}

func Exec(ctx context.Context, db *DB, query string, args ...any) (_ int64, err error) {
	query = db.query(query)
	ctx, done := db.observe(ctx, operationOf(query), query)
	defer func() { done(err) }()

	result, err := db.querier(ctx).ExecContext(ctx, query, args...)
	if err != nil {
		return 0, mapError(err)
	}

	return result.RowsAffected()
}
