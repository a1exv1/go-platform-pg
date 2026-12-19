//go:build integration

package pg_test

import (
	"slices"
	"testing"

	pg "github.com/a1exv1/go-platform-pg"
)

func TestCustomTypes(t *testing.T) {
	t.Parallel()
	cfg := srv.Config(t)
	admin(t, cfg.Database, "CREATE TYPE order_status AS ENUM ('new', 'paid')")
	admin(t, cfg.Database, "CREATE TYPE address AS (street text, city text)")
	db := startDB(t, cfg, pg.WithTypes("order_status", "address"))

	var status string
	var statuses []string
	if err := db.Pool().QueryRow(t.Context(), "SELECT 'paid'::order_status, ARRAY['new', 'paid']::order_status[]").Scan(&status, &statuses); err != nil {
		t.Fatal(err)
	}
	if status != "paid" || !slices.Equal(statuses, []string{"new", "paid"}) {
		t.Fatalf("enum = %q %v", status, statuses)
	}
	type address struct {
		Street string
		City   string
	}
	var a address
	var as []address
	if err := db.Pool().QueryRow(t.Context(), "SELECT ROW('Main', 'Riga')::address, ARRAY[ROW('A', 'B')::address]").Scan(&a, &as); err != nil {
		t.Fatal(err)
	}
	if a != (address{"Main", "Riga"}) || len(as) != 1 || as[0] != (address{"A", "B"}) {
		t.Fatalf("composite = %+v %+v", a, as)
	}
}
