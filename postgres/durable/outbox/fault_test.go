package outbox_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
)

func setupFault(t *testing.T, topics map[string]outbox.TopicConfig) (*outbox.Outbox, *dbtx.DB, *durabletest.Faults) {
	t.Helper()
	sqlDB, faults := durabletest.NewFaultDB(t)
	db := dbtx.New(sqlDB)
	for name, c := range topics {
		c.Backoff = noBackoff
		topics[name] = c
	}
	o, err := outbox.New(outbox.Config{DB: db, Topics: topics})
	if err != nil {
		t.Fatal(err)
	}
	return o, db, faults
}

// FM-18 for ordered publishing: the sequence number and the event are
// written in one transaction. Killing the connection between them consumes
// no sequence number, so the stream has no gap.
func TestPublishKilledBetweenStatements(t *testing.T) {
	ctx := t.Context()
	o, db, faults := setupFault(t, map[string]outbox.TopicConfig{"orders": {Ordered: true}})
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: InsertOrderedEvent ", Action: durabletest.KillBefore})
	err := db.RunInTx(ctx, func(txCtx context.Context) error {
		_, err := o.Publish(txCtx, outbox.Event{Topic: "orders", Type: "e", AggregateKey: "o1"})
		return err
	})
	if !errors.Is(err, durabletest.ErrInjected) || rule.Fired() != 1 {
		t.Fatalf("fired=%d err=%v", rule.Fired(), err)
	}
	publish(t, o, db, "orders", "o1", 2)
	rec := &durabletest.Recorder{}
	drain(t, relay(t, o, outbox.RelayConfig{Publisher: rec}))
	if s := seqs(rec.Messages(), "o1"); fmt.Sprint(s) != "[1 2]" {
		t.Fatalf("seqs = %v", s)
	}
}

// FM-7 for an ordered relay: advancing the stream past seq 1 committed but
// the acknowledgement was lost. The relay gives up the pass; after its lease
// expires the next pass continues from the committed position, so nothing
// is published twice and order holds.
func TestRelayAdvanceLostCommitAck(t *testing.T) {
	ctx := t.Context()
	o, db, faults := setupFault(t, map[string]outbox.TopicConfig{"orders": {Ordered: true}})
	publish(t, o, db, "orders", "o1", 3)
	rec := &durabletest.Recorder{}
	r := relay(t, o, outbox.RelayConfig{Publisher: rec, LeaseDuration: 200 * time.Millisecond})
	rule := faults.Arm(durabletest.Rule{Point: durabletest.Commit, Match: "name: SetStreamPosition ", Action: durabletest.LoseReply})
	if _, err := r.RunOnce(ctx); !errors.Is(err, durabletest.ErrInjected) || rule.Fired() != 1 {
		t.Fatalf("fired=%d err=%v", rule.Fired(), err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(rec.Messages()) < 3 && time.Now().Before(deadline) {
		if _, err := r.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s := seqs(rec.Messages(), "o1"); fmt.Sprint(s) != "[1 2 3]" {
		t.Fatalf("seqs = %v", s)
	}
}

// FM-7 for the unordered relay: the connection drops while marking a
// published batch. With a lost reply the mark was applied and nothing is
// republished; killed before the mark was sent, the events are published
// again with the same IDs once their lease expires (at least once).
func TestUnorderedMarkPublishedConnectionDropped(t *testing.T) {
	for name, action := range map[string]durabletest.Action{"kill": durabletest.KillBefore, "lost-reply": durabletest.LoseReply} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			o, db, faults := setupFault(t, map[string]outbox.TopicConfig{"plays": {}})
			publish(t, o, db, "plays", "", 2)
			rec := &durabletest.Recorder{}
			r := relay(t, o, outbox.RelayConfig{Publisher: rec, LeaseDuration: 200 * time.Millisecond})
			rule := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "name: MarkEventsPublished ", Action: action})
			if _, err := r.RunOnce(ctx); !errors.Is(err, durabletest.ErrInjected) || rule.Fired() != 1 {
				t.Fatalf("fired=%d err=%v", rule.Fired(), err)
			}
			time.Sleep(300 * time.Millisecond) // past the event leases
			drain(t, r)
			msgs := rec.Messages()
			ids := map[string]int{}
			for _, m := range msgs {
				ids[m.ID]++
			}
			want := 2
			if action == durabletest.KillBefore {
				want = 4
			}
			if len(msgs) != want || len(ids) != 2 {
				t.Fatalf("published %d messages with %d distinct IDs, want %d and 2", len(msgs), len(ids), want)
			}
			var pending int
			_ = db.DB().QueryRowContext(ctx, `SELECT count(*) FROM durable.outbox_events WHERE status <> 'published'`).Scan(&pending)
			if pending != 0 {
				t.Fatalf("%d events not recorded as published", pending)
			}
		})
	}
}
