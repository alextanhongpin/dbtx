package cache_test

import (
	"context"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/cache"
)

// A computation that outlived its lease cannot store after the key was
// invalidated, purged and claimed again.
func TestOldComputeAfterPurgedTombstone(t *testing.T) {
	ctx := t.Context()
	c, db := setup(t)
	opts := cache.Options{TTL: time.Minute, ComputeTTL: time.Hour} // no renewal during the test
	compute := func(v int) (release func()) {
		started, gate, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			_, _ = c.GetOrCompute(ctx, "k", opts, func(context.Context) (int, error) {
				close(started)
				<-gate
				return v, nil
			})
		}()
		<-started
		return func() { close(gate); <-done }
	}
	old := compute(1)
	if err := c.Delete(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	// The holder stopped renewing (a pause or a lost connection).
	if _, err := db.DB().ExecContext(ctx, `UPDATE durable.cache SET compute_expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Purge(ctx, 0); err != nil || n != 1 {
		t.Fatalf("purged %d %v", n, err)
	}
	current := compute(2)
	old()
	if v, ok, err := c.Get[int](ctx, "k"); err != nil || ok {
		t.Fatalf("old computation stored %d after the invalidation (%v)", v, err)
	}
	current()
	if v, ok, err := c.Get[int](ctx, "k"); err != nil || !ok || v != 2 {
		t.Fatalf("got %d %v %v, want 2", v, ok, err)
	}
}
