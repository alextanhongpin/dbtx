package jobs_test

import (
	"strings"
	"testing"
)

// A claim must read only the rows it returns: with a backlog of one kind it
// used to scan and sort every claimable execution (~100k rows, ~35ms per
// poll). executions_claim_idx matches its filter and order.
func TestClaimUsesClaimIndex(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t, "a", "b")
	e.exec(t, `INSERT INTO durable.executions (id, queue, kind, payload, status, max_attempts, run_at)
		SELECT gen_random_uuid(), 'default', CASE WHEN g % 2 = 0 THEN 'a' ELSE 'b' END, '{}', 'pending', 10,
		       now() - interval '1 hour' + g * interval '1 ms'
		FROM generate_series(1, 50000) g`)
	e.exec(t, `ANALYZE durable.executions`)
	rows, err := e.db.DB().QueryContext(ctx, `EXPLAIN
		SELECT e.id FROM durable.executions e
		WHERE e.queue = 'default' AND e.kind = 'a'
		  AND NOT e.cancel_requested
		  AND ((e.status = 'pending' AND e.run_at <= now())
		    OR (e.status = 'running' AND e.lease_expires_at <= now() AND e.attempts < e.max_attempts))
		ORDER BY e.run_at, e.id
		LIMIT 10
		FOR UPDATE SKIP LOCKED`)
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
	if !strings.Contains(plan, "executions_claim_idx") || strings.Contains(plan, "Seq Scan") || strings.Contains(plan, "Sort") {
		t.Fatalf("claim does not use executions_claim_idx:\n%s", plan)
	}
}
