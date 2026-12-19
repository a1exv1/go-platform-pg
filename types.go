package pg

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// arrayTypesSQL отбирает из имён массивов те, что существуют. to_regtype
// понимает имена со схемой и search_path.
const arrayTypesSQL = "-- name: PgExistingArrayTypes :many\nSELECT n FROM unnest($1::text[]) AS n WHERE to_regtype(n) IS NOT NULL"

// loadTypes регистрирует на соединении типы из WithTypes и их массивы.
// pgx не разделяет загруженные типы между соединениями: EnumCodec не
// потокобезопасен, поэтому загрузка идёт на каждом соединении.
func (db *DB) loadTypes(ctx context.Context, conn *pgx.Conn) error {
	if len(db.opts.types) == 0 {
		return nil
	}
	arrays := make([]string, len(db.opts.types))
	for i, n := range db.opts.types {
		arrays[i] = arrayTypeName(n)
	}
	rows, err := conn.Query(ctx, arrayTypesSQL, arrays)
	if err != nil {
		return fmt.Errorf("pg: load types: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("pg: load types: %w", err)
	}
	existing := make(map[string]bool, len(found))
	for _, n := range found {
		existing[n] = true
	}
	types, err := conn.LoadTypes(ctx, typeNames(db.opts.types, existing))
	if err != nil {
		return fmt.Errorf("pg: load types: %w", err)
	}
	conn.TypeMap().RegisterTypes(types)
	return nil
}

// arrayTypeName возвращает имя типа массива: "_name" или "schema._name".
func arrayTypeName(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[:i+1] + "_" + name[i+1:]
	}
	return "_" + name
}

// typeNames возвращает имена для LoadTypes: каждый тип и следом его
// массив, если массив существует.
func typeNames(names []string, existingArrays map[string]bool) []string {
	out := make([]string, 0, 2*len(names))
	for _, n := range names {
		out = append(out, n)
		if a := arrayTypeName(n); existingArrays[a] {
			out = append(out, a)
		}
	}
	return out
}
