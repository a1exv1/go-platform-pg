package connstr_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/a1exv1/go-platform-pg/internal/connstr"
)

func TestBuildQuoting(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, value, want string
	}{
		{"quote", `a'b`, `application_name='a\'b'`},
		{"backslash", `c\d`, `application_name='c\\d'`},
		{"space", `x y`, `application_name='x y'`},
		{"empty", ``, `application_name=''`},
		{"equals", `k=v`, `application_name='k=v'`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := connstr.Build([]connstr.KV{{Key: "application_name", Value: tt.value}})
			if got != tt.want {
				t.Fatalf("Build = %q, want %q", got, tt.want)
			}
			cfg, err := pgconn.ParseConfig("host=localhost " + got)
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			if v := cfg.RuntimeParams["application_name"]; v != tt.value {
				t.Fatalf("round trip = %q, want %q", v, tt.value)
			}
		})
	}
}

func TestBuildJoinsWithSpaces(t *testing.T) {
	t.Parallel()
	got := connstr.Build([]connstr.KV{{Key: "host", Value: "h"}, {Key: "port", Value: "1"}})
	if want := "host='h' port='1'"; got != want {
		t.Fatalf("Build = %q, want %q", got, want)
	}
}
