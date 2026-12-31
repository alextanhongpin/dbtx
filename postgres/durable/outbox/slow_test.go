package outbox_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
)

// Events a slow relay claimed but had no time for go back before their lease
// expires, without spending an attempt. Otherwise another relay marks them
// dead although nothing ever handled them.
func TestSlowRelayDoesNotDeadLetterUntriedEvents(t *testing.T) {
	const (
		events = 8
		work   = 100 * time.Millisecond
		lease  = 600 * time.Millisecond
	)
	oneTopic := map[string]outbox.TopicConfig{"t0": {MaxAttempts: 1}}
	manyTopics := map[string]outbox.TopicConfig{}
	for i := range events {
		manyTopics[fmt.Sprint("t", i)] = outbox.TopicConfig{MaxAttempts: 1}
	}
	var (
		mu  sync.Mutex
		ran map[string]int
	)
	record := func(ms ...outbox.Message) {
		time.Sleep(work)
		mu.Lock()
		defer mu.Unlock()
		for _, m := range ms {
			ran[m.ID]++
		}
	}
	for name, tc := range map[string]struct {
		topics map[string]outbox.TopicConfig
		cfg    outbox.RelayConfig
	}{
		"handler": {oneTopic, outbox.RelayConfig{Handler: func(_ context.Context, m outbox.Message) error {
			record(m)
			return nil
		}}},
		"publisher": {manyTopics, outbox.RelayConfig{Publisher: outbox.PublisherFunc(func(_ context.Context, ms []outbox.Message) (int, error) {
			record(ms...)
			return len(ms), nil
		})}},
	} {
		t.Run(name, func(t *testing.T) {
			o, db := setup(t, tc.topics)
			for i := range events {
				publish(t, o, db, fmt.Sprint("t", i%len(tc.topics)), "", 1)
			}
			ran = map[string]int{}
			tc.cfg.LeaseDuration = lease
			tc.cfg.PollInterval = 10 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			var wg sync.WaitGroup
			for range 2 {
				r := relay(t, o, tc.cfg)
				wg.Go(func() { _ = r.Run(ctx) })
			}
			deadline := time.Now().Add(20 * time.Second)
			var c outbox.Counts
			for {
				var err error
				if c, err = o.Count(t.Context(), ""); err != nil {
					t.Error(err)
					break
				}
				if c.Pending+c.Running == 0 || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			wg.Wait()
			if c != (outbox.Counts{}) {
				t.Errorf("left over: %+v", c)
			}
			if len(ran) != events {
				t.Errorf("%d of %d events ran", len(ran), events)
			}
		})
	}
}

// Events returned untried keep their place in the queue, so a slow topic
// cannot starve one claimed after it.
func TestUntriedEventsKeepTheirPlace(t *testing.T) {
	ctx := t.Context()
	o, db := setup(t, map[string]outbox.TopicConfig{"a": {}, "b": {}})
	publish(t, o, db, "a", "", 2)
	publish(t, o, db, "b", "", 1)
	publish(t, o, db, "a", "", 2)
	var topics []string
	r := relay(t, o, outbox.RelayConfig{LeaseDuration: 400 * time.Millisecond, Handler: func(_ context.Context, m outbox.Message) error {
		topics = append(topics, m.Topic)
		time.Sleep(110 * time.Millisecond) // time for one event per claim
		return nil
	}})
	for range 5 {
		if _, err := r.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var charged int
		if err := db.DB().QueryRowContext(ctx, `SELECT count(*) FROM durable.outbox_events
			WHERE status <> 'published' AND (status <> 'pending' OR attempts <> 0)`).Scan(&charged); err != nil || charged != 0 {
			t.Fatalf("%d untried events held or charged: %v", charged, err)
		}
	}
	if fmt.Sprint(topics) != "[a a b a a]" {
		t.Fatalf("handled %v", topics)
	}
}
