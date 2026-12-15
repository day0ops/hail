package projection

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestRejectedStateClassifiesStoreErrors(t *testing.T) {
	wrap := func(code string) error {
		return fmt.Errorf("store: upsert terminal t1: %w", &pgconn.PgError{Code: code})
	}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nul byte", wrap("22021"), "22021"},
		{"numeric out of range", wrap("22003"), "22003"},
		{"check violation", wrap("23514"), "23514"},
		{"connection failure", wrap("08006"), ""},
		{"too many connections", wrap("53300"), ""},
		{"admin shutdown", wrap("57P01"), ""},
		{"undefined table", wrap("42P01"), ""},
		{"deadline", fmt.Errorf("store: %w", context.DeadlineExceeded), ""},
		{"canceled", context.Canceled, ""},
		{"other", errors.New("dial tcp: connection refused"), ""},
	}
	for _, c := range cases {
		if got := rejectedState(c.err); got != c.want {
			t.Errorf("%s: rejectedState = %q, want %q", c.name, got, c.want)
		}
	}
}
