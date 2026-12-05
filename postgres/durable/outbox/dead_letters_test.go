package outbox_test

import (
	"strings"
	"testing"
	"time"

	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
)

func TestDeadLettersByTopic(t *testing.T) {
	ctx := t.Context()
	o, db := setup(t, map[string]outbox.TopicConfig{"a": {}, "b": {}})
	// Created in one order, died in another: DeadLetters follows death.
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO durable.outbox_events
		(id, topic, type, payload, status, attempts, last_error, created_at, updated_at) VALUES
		(gen_random_uuid(), 'a', 'a-died-last',  '{}', 'dead', 10, 'boom', now() - interval '3 hour', now() - interval '1 hour'),
		(gen_random_uuid(), 'a', 'a-died-first', '{}', 'dead', 10, 'boom', now() - interval '1 hour', now() - interval '3 hour'),
		(gen_random_uuid(), 'b', 'b-dead',       '{}', 'dead', 10, 'boom', now(), now() - interval '2 hour'),
		(gen_random_uuid(), 'a', 'a-pending',    '{}', 'pending', 0, NULL, now(), now())`); err != nil {
		t.Fatal(err)
	}
	types := func(topic string, limit int) []string {
		t.Helper()
		dead, err := o.DeadLetters(ctx, topic, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range dead {
			if d.DiedAt.IsZero() || d.LastError != "boom" || d.Attempts != 10 {
				t.Fatalf("dead event %+v", d)
			}
			if topic != "" && d.Topic != topic {
				t.Fatalf("DeadLetters(%q) returned topic %q", topic, d.Topic)
			}
			out = append(out, d.Type)
		}
		return out
	}
	if got := strings.Join(types("a", 10), ","); got != "a-died-first,a-died-last" {
		t.Fatalf("topic a: %s", got)
	}
	if got := strings.Join(types("b", 10), ","); got != "b-dead" {
		t.Fatalf("topic b: %s", got)
	}
	if got := strings.Join(types("", 10), ","); got != "a-died-first,b-dead,a-died-last" {
		t.Fatalf("all topics: %s", got)
	}
	if got := strings.Join(types("", 2), ","); got != "a-died-first,b-dead" {
		t.Fatalf("limit 2: %s", got)
	}
	if got := types("missing", 10); len(got) != 0 {
		t.Fatalf("unknown topic: %v", got)
	}

	// DiedAt is the cutoff PurgeDead compares: purging dead events older than
	// 90 minutes leaves only the one that died an hour ago.
	if n, err := o.PurgeDead(ctx, "", time.Now().Add(-90*time.Minute), 0); err != nil || n != 2 {
		t.Fatalf("PurgeDead = %d, %v; want 2", n, err)
	}
	if got := strings.Join(types("", 10), ","); got != "a-died-last" {
		t.Fatalf("after purge: %s", got)
	}
}

func TestDeadLettersUsesDeadIndex(t *testing.T) {
	ctx := t.Context()
	_, db := setup(t, map[string]outbox.TopicConfig{"a": {}})
	for _, q := range []string{
		`INSERT INTO durable.outbox_events (id, topic, type, payload, status, updated_at)
		 SELECT gen_random_uuid(), CASE WHEN g % 10 = 0 THEN 'b' ELSE 'a' END, 'e', '{}',
		        CASE WHEN g % 100 = 0 THEN 'dead' ELSE 'published' END, now() - g * interval '1 s'
		 FROM generate_series(1, 50000) g`,
		`ANALYZE durable.outbox_events`,
	} {
		if _, err := db.DB().ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.DB().QueryContext(ctx, `EXPLAIN SELECT id FROM durable.outbox_events
		WHERE status = 'dead' AND ('b' = '' OR topic = 'b') ORDER BY updated_at, id LIMIT 100`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan += line + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "outbox_events_dead_idx") || strings.Contains(plan, "Seq Scan") {
		t.Fatalf("DeadLetters does not use outbox_events_dead_idx:\n%s", plan)
	}
}
