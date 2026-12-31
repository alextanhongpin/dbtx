package cache_test

import (
	"context"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/cache"
)

// computeWithoutLease starts a computation of "k" that holds no lease (another
// caller does) and blocks in fn. finish lets it store 1 and waits for it.
func computeWithoutLease(t *testing.T, c *cache.Cache) (finish func()) {
	t.Helper()
	ctx := t.Context()
	opts := cache.Options{TTL: time.Minute, ComputeTTL: 50 * time.Millisecond}
	compute := func(v int) (release func()) {
		started, gate, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			if got, err := c.GetOrCompute(ctx, "k", opts, func(context.Context) (int, error) {
				close(started)
				<-gate
				return v, nil
			}); err != nil || got != v {
				t.Errorf("computation returned %d %v, want %d", got, err, v)
			}
		}()
		<-started
		return func() { close(gate); <-done }
	}
	holder := compute(0)
	opts.OnContention = cache.ComputeAnyway
	other := compute(1)
	return func() { other(); holder() }
}

// A computation without the lease does not overwrite a value written, or an
// invalidation made, while it ran.
func TestLeaselessComputeKeepsNewerWrite(t *testing.T) {
	t.Run("set", func(t *testing.T) {
		ctx := t.Context()
		c, _ := setup(t)
		finish := computeWithoutLease(t, c)
		if err := c.Set(ctx, "k", 2, time.Minute, 0); err != nil {
			t.Fatal(err)
		}
		finish()
		if v, ok, err := c.Get[int](ctx, "k"); err != nil || !ok || v != 2 {
			t.Fatalf("got %d %v %v, want the newer value", v, ok, err)
		}
	})
	t.Run("delete", func(t *testing.T) {
		ctx := t.Context()
		c, _ := setup(t)
		finish := computeWithoutLease(t, c)
		if err := c.Delete(ctx, "k"); err != nil {
			t.Fatal(err)
		}
		finish()
		if v, ok, err := c.Get[int](ctx, "k"); err != nil || ok {
			t.Fatalf("stale value %d stored after invalidation (%v)", v, err)
		}
	})
}

// Without a newer write, a computation without the lease is stored.
func TestLeaselessComputeStores(t *testing.T) {
	c, _ := setup(t)
	computeWithoutLease(t, c)()
	if v, ok, err := c.Get[int](t.Context(), "k"); err != nil || !ok || v != 1 {
		t.Fatalf("got %d %v %v", v, ok, err)
	}
}
