package querymeta_test

import (
	"testing"

	"github.com/a1exv1/go-platform-pg/internal/querymeta"
)

func TestName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, sql, want string
	}{
		{"one", "-- name: GetOrder :one\nSELECT 1", "GetOrder"},
		{"many", "-- name: ListOrders :many\nSELECT * FROM orders", "ListOrders"},
		{"no space", "--name: X :exec", "X"},
		{"leading blank lines", "  \n\t\n-- name: Y :batchexec\nINSERT", "Y"},
		{"crlf", "-- name: W :one\r\nSELECT 1", "W"},
		{"block comment", "/* name: Z :one */ SELECT", "Z"},
		{"comment after query", "SELECT 1 -- name: X :one", ""},
		{"comment without name", "-- GetOrder\nSELECT", ""},
		{"empty", "", ""},
		{"name with dash", "-- name: Get-Order :one\nSELECT", ""},
		{"name with space", "-- name: Get Order :one\nSELECT", ""},
		{"no command", "-- name: GetOrder\nSELECT", ""},
		{"empty name", "-- name:  :one\nSELECT", ""},
		{"unterminated block", "/* name: Z :one", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := querymeta.Name(tt.sql); got != tt.want {
				t.Fatalf("Name(%q) = %q, want %q", tt.sql, got, tt.want)
			}
		})
	}
}

func BenchmarkName(b *testing.B) {
	const sql = "-- name: GetOrder :one\nSELECT id, status FROM orders WHERE id = $1"
	b.ReportAllocs()
	for b.Loop() {
		if querymeta.Name(sql) == "" {
			b.Fatal("no name")
		}
	}
}

func TestNameAllocs(t *testing.T) {
	const sql = "-- name: GetOrder :one\nSELECT id FROM orders WHERE id = $1"
	if n := testing.AllocsPerRun(100, func() { querymeta.Name(sql) }); n != 0 {
		t.Fatalf("allocs = %v, want 0", n)
	}
}
