package outbox_test

import (
	"errors"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/outbox"
)

// Regression: a publish error whose text PostgreSQL rejects (NUL or invalid
// UTF-8) still spends an attempt and reaches the failure policy, for ordered
// streams (including the gap reason written by HeadPark) and unordered events.
func TestUnstorableErrorTextStillFails(t *testing.T) {
	ctx := t.Context()
	o, db := setup(t, map[string]outbox.TopicConfig{
		"park":  {Ordered: true, MaxAttempts: 1, OnHeadFailure: outbox.HeadPark},
		"block": {Ordered: true, MaxAttempts: 1, OnHeadFailure: outbox.HeadBlock},
		"plain": {MaxAttempts: 1},
	})
	publish(t, o, db, "park", "a", 2)
	publish(t, o, db, "block", "a", 1)
	publish(t, o, db, "plain", "", 1)
	rec := &durabletest.Recorder{Fail: func(m outbox.Message) error {
		if m.IsGap || (m.Topic == "park" && m.Seq == 2) {
			return nil
		}
		return errors.New("broker said: \x00\xff!")
	}}
	r := relay(t, o, outbox.RelayConfig{Publisher: rec})
	for range 3 {
		if _, err := r.RunOnce(ctx); err != nil {
			t.Error(err)
		}
	}
	if si, err := o.Stream(ctx, "park", "a"); err != nil || si.LastPublishedSeq != 2 {
		t.Errorf("park: %+v %v", si, err)
	}
	const want = "broker said: \uFFFD\uFFFD!"
	if si, err := o.Stream(ctx, "block", "a"); err != nil || si.Status != "blocked" || si.LastError != want {
		t.Errorf("block: %+v %v", si, err)
	}
	if dead, err := o.DeadLetters(ctx, "plain", 0); err != nil || len(dead) != 1 || dead[0].LastError != want {
		t.Errorf("plain: %+v %v", dead, err)
	}
}
