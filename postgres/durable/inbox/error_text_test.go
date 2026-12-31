package inbox_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable/inbox"
)

// Regression: an apply error whose text PostgreSQL rejects (NUL or invalid
// UTF-8, e.g. from a remote response) is still counted, so the message parks
// instead of failing every later Receive of its stream.
func TestUnstorableErrorTextStillParks(t *testing.T) {
	in, _ := setupCfg(t, inbox.Config{MaxAttempts: 1})
	apply := func(_ context.Context, m inbox.Message) error {
		if m.Seq == 2 {
			return errors.New("remote said: \x00\xff!")
		}
		return nil
	}
	receiveAll(t, in, apply, 2, 1)
	parked, err := in.Parked(t.Context(), "", 0)
	if err != nil || len(parked) != 1 {
		t.Fatalf("parked %+v, %v", parked, err)
	}
	if got, want := parked[0].LastError, "remote said: \uFFFD\uFFFD!"; got != want {
		t.Fatalf("last error %q, want %q", got, want)
	}
}
