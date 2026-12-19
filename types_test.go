package pg

import (
	"slices"
	"testing"
)

func TestArrayTypeName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"order_status":        "_order_status",
		"orders.order_status": "orders._order_status",
	} {
		if got := arrayTypeName(in); got != want {
			t.Errorf("arrayTypeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTypeNamesWithArrays(t *testing.T) {
	t.Parallel()
	got := typeNames([]string{"order_status", "money_amount", "orders.kind"},
		map[string]bool{"_order_status": true, "orders._kind": true})
	want := []string{"order_status", "_order_status", "money_amount", "orders.kind", "orders._kind"}
	if !slices.Equal(got, want) {
		t.Fatalf("typeNames = %v, want %v", got, want)
	}
}
