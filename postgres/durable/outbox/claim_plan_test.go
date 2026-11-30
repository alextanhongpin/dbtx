package outbox_test

import (
	"strings"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
)

// The planner cannot see how many topics the claim's limits hold or each
// topic's LIMIT, so with a backlog its cost estimate crosses jit_above_cost
// and every claim would spend ~10ms compiling a ~1ms plan. The claim runs in
// a function declared with jit = off; this guards that setting.
func TestUnorderedClaimPlannedWithoutJIT(t *testing.T) {
	ctx := t.Context()
	_, db := setup(t, map[string]outbox.TopicConfig{"t": {}})
	var config string
	if err := db.DB().QueryRowContext(ctx, `SELECT coalesce(array_to_string(proconfig, ','), '')
		FROM pg_proc WHERE oid = 'durable.claim_unordered_events(jsonb, text, bigint)'::regprocedure`).Scan(&config); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config, "jit=off") {
		t.Fatalf("durable.claim_unordered_events config = %q, want jit=off", config)
	}
}

// The function must claim exactly like the inline query did: per-topic
// limits, oldest first, and only events that are due.
func TestUnorderedClaimFunctionLimitsPerTopic(t *testing.T) {
	ctx := t.Context()
	_, db := setup(t, map[string]outbox.TopicConfig{"a": {}, "b": {}})
	sqlDB := db.DB()
	for _, q := range []string{
		`INSERT INTO durable.outbox_events (id, topic, type, payload, run_at)
		 SELECT gen_random_uuid(), 'a', 'e', '{}', now() - interval '1 hour' + g * interval '1 s'
		 FROM generate_series(1, 5) g`,
		`INSERT INTO durable.outbox_events (id, topic, type, payload, run_at)
		 SELECT gen_random_uuid(), 'b', 'e', '{}', now() - interval '1 hour' FROM generate_series(1, 2) g`,
		`INSERT INTO durable.outbox_events (id, topic, type, payload, run_at)
		 VALUES (gen_random_uuid(), 'b', 'future', '{}', now() + interval '1 hour')`,
	} {
		if _, err := sqlDB.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := sqlDB.QueryContext(ctx, `SELECT topic, type, run_at FROM
		durable.claim_unordered_events('{"a": "3", "b": "10"}', 'test', 30000000)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int{}
	var last time.Time
	for rows.Next() {
		var topic, typ string
		var runAt time.Time
		if err := rows.Scan(&topic, &typ, &runAt); err != nil {
			t.Fatal(err)
		}
		if typ == "future" {
			t.Fatal("claimed an event that is not due")
		}
		if runAt.Before(last) {
			t.Fatalf("claimed events not ordered by run_at: %v after %v", runAt, last)
		}
		last = runAt
		got[topic]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got["a"] != 3 || got["b"] != 2 {
		t.Fatalf("claimed %v, want a:3 b:2", got)
	}
}
