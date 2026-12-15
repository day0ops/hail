package store_test

import (
	"context"
	"testing"

	"github.com/day0ops/hail/services/history-service/internal/store"
)

func TestNewPoolRejectsUnknownZone(t *testing.T) {
	for _, zone := range []string{"Mars/Olympus", "", "Local"} {
		if _, err := store.NewPool(context.Background(), "postgres://u:p@localhost/db", zone); err == nil {
			t.Errorf("zone %q: want error", zone)
		}
	}
}
