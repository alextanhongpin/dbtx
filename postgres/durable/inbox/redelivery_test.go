package inbox_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/inbox"
)

func position(t *testing.T, db *dbtx.DB) (last int64) {
	t.Helper()
	if err := db.DB().QueryRowContext(t.Context(),
		`SELECT last_applied_seq FROM durable.inbox_streams WHERE source = 'orders' AND aggregate_key = 'o1'`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	return last
}

// A buffered message that is redelivered and applied directly leaves the
// buffer, so no later call applies it again or rewinds the stream.
func TestRedeliveredBufferedMessageLeavesBuffer(t *testing.T) {
	ctx := t.Context()
	in, db := setupCfg(t, inbox.Config{MaxAttempts: 1})
	a := &applied{fail: map[int64]int{2: 1}}
	receiveAll(t, in, a.apply(db), 2, 1) // applying 1 drains 2, which fails and parks
	receiveAll(t, in, a.apply(db), 2, 3) // the redelivery of 2 succeeds
	if gaps, err := in.Gaps(ctx, 0); err != nil || len(gaps) != 0 {
		t.Fatalf("gaps %+v %v", gaps, err)
	}
	if parked, err := in.Parked(ctx, "", 0); err != nil || len(parked) != 0 {
		t.Fatalf("parked %+v %v", parked, err)
	}
	if _, _, _, err := in.SkipGap(ctx, "orders", "o1", a.apply(db)); !errors.Is(err, durable.ErrNotFound) {
		t.Fatalf("skip gap: %v", err)
	}
	if p := projected(t, db); fmt.Sprint(p) != "[1 2 3]" {
		t.Fatalf("projection %v", p)
	}
	if last := position(t, db); last != 3 {
		t.Fatalf("stream at %d, want 3", last)
	}
}

// Rows left in the buffer by earlier versions, at or before the stream
// position, are ignored and removed by the next drain.
func TestStaleBufferedRowIgnored(t *testing.T) {
	ctx := t.Context()
	in, db := setupCfg(t, inbox.Config{})
	a := &applied{}
	receiveAll(t, in, a.apply(db), 1, 2, 3)
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO durable.inbox_pending (source, aggregate_key, seq, message_id)
		VALUES ('orders', 'o1', 2, 'm2')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `UPDATE durable.inbox_streams SET gap_since = now()`); err != nil {
		t.Fatal(err)
	}
	if gaps, err := in.Gaps(ctx, 0); err != nil || len(gaps) != 0 {
		t.Fatalf("gaps %+v %v", gaps, err)
	}
	if _, _, _, err := in.SkipGap(ctx, "orders", "o1", a.apply(db)); !errors.Is(err, durable.ErrNotFound) {
		t.Fatalf("skip gap without gap: %v", err)
	}
	receiveAll(t, in, a.apply(db), 5) // a real gap at 4
	if gaps, _ := in.Gaps(ctx, 0); len(gaps) != 1 || gaps[0].LastApplied != 3 || gaps[0].NextBuffered != 5 {
		t.Fatalf("gaps %+v", gaps)
	}
	from, to, n, err := in.SkipGap(ctx, "orders", "o1", a.apply(db))
	if err != nil || from != 4 || to != 4 || n != 1 {
		t.Fatalf("skip %d..%d applied %d: %v", from, to, n, err)
	}
	if p := projected(t, db); fmt.Sprint(p) != "[1 2 3 5]" {
		t.Fatalf("projection %v", p)
	}
	if last := position(t, db); last != 5 {
		t.Fatalf("stream at %d, want 5", last)
	}
	var left int
	if err := db.DB().QueryRowContext(ctx, `SELECT count(*) FROM durable.inbox_pending`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d buffered rows left: %v", left, err)
	}
}
