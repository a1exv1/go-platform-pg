//go:build integration

package pg_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	pg "github.com/a1exv1/go-platform-pg"
)

// Код ниже повторяет то, что sqlc генерирует для pgx/v5 (sql_package:
// pgx/v5) с запросами :exec, :one, :many, :copyfrom и :batchexec.

type DBTX interface {
	Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error)
	Query(context.Context, string, ...interface{}) (pgx.Rows, error)
	QueryRow(context.Context, string, ...interface{}) pgx.Row
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

type Queries struct{ db DBTX }

func NewQueries(db DBTX) *Queries { return &Queries{db: db} }

const insertItem = `-- name: InsertItem :exec
INSERT INTO items (id, v) VALUES ($1, $2)
`

func (q *Queries) InsertItem(ctx context.Context, id, v int32) error {
	_, err := q.db.Exec(ctx, insertItem, id, v)
	return err
}

const getItem = `-- name: GetItem :one
SELECT v FROM items WHERE id = $1
`

func (q *Queries) GetItem(ctx context.Context, id int32) (int32, error) {
	var v int32
	err := q.db.QueryRow(ctx, getItem, id).Scan(&v)
	return v, err
}

const listItems = `-- name: ListItems :many
SELECT id FROM items ORDER BY id
`

func (q *Queries) ListItems(ctx context.Context) ([]int32, error) {
	rows, err := q.db.Query(ctx, listItems)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		items = append(items, id)
	}
	return items, rows.Err()
}

type CopyItemsParams struct{ ID, V int32 }

type iteratorForCopyItems struct {
	rows                 []CopyItemsParams
	skippedFirstNextCall bool
}

func (r *iteratorForCopyItems) Next() bool {
	if len(r.rows) == 0 {
		return false
	}
	if !r.skippedFirstNextCall {
		r.skippedFirstNextCall = true
		return true
	}
	r.rows = r.rows[1:]
	return len(r.rows) > 0
}

func (r iteratorForCopyItems) Values() ([]interface{}, error) {
	return []interface{}{r.rows[0].ID, r.rows[0].V}, nil
}

func (iteratorForCopyItems) Err() error { return nil }

func (q *Queries) CopyItems(ctx context.Context, arg []CopyItemsParams) (int64, error) {
	return q.db.CopyFrom(ctx, []string{"items"}, []string{"id", "v"}, &iteratorForCopyItems{rows: arg})
}

const bumpItem = `-- name: BumpItem :batchexec
UPDATE items SET v = v + 1 WHERE id = $1
`

func (q *Queries) BumpItem(ctx context.Context, ids []int32) error {
	batch := &pgx.Batch{}
	for _, id := range ids {
		batch.Queue(bumpItem, id)
	}
	br := q.db.SendBatch(ctx, batch)
	defer br.Close()
	for range ids {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return br.Close()
}

func TestSqlcStyleCode(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	db := startDB(t, srv.Config(t), pg.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))))

	// Вне транзакции — через пул.
	if err := NewQueries(db.Executor(t.Context())).InsertItem(t.Context(), 1, 10); err != nil {
		t.Fatal(err)
	}
	// Внутри Do — те же методы на транзакции.
	err := db.Do(t.Context(), func(ctx context.Context) error {
		q := NewQueries(db.Executor(ctx))
		if _, err := q.CopyItems(ctx, []CopyItemsParams{{2, 20}, {3, 30}}); err != nil {
			return err
		}
		if err := q.BumpItem(ctx, []int32{1, 2}); err != nil {
			return err
		}
		v, err := q.GetItem(ctx, 2)
		if err != nil {
			return err
		}
		if v != 21 {
			t.Errorf("GetItem(2) = %d, want 21", v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := NewQueries(db.Executor(t.Context())).ListItems(t.Context())
	if err != nil || !slices.Equal(ids, []int32{1, 2, 3}) {
		t.Fatalf("ListItems = %v (%v)", ids, err)
	}

	var names []string
	for _, s := range spans.Ended() {
		names = append(names, s.Name())
	}
	for _, want := range []string{"InsertItem", "BEGIN", "COPY items", "BATCH BumpItem", "GetItem", "COMMIT", "ListItems"} {
		if !slices.Contains(names, want) {
			t.Errorf("no span %q in %v", want, names)
		}
	}
}
