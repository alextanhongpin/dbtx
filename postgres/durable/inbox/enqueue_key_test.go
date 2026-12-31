package inbox_test

import (
	"errors"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable"
	"github.com/alextanhongpin/dbtx/postgres/durable/inbox"
	"github.com/alextanhongpin/dbtx/postgres/durable/jobs"
)

// Messages whose source and ID join to the same text get their own jobs.
func TestEnqueueKeysDoNotCollide(t *testing.T) {
	ctx := t.Context()
	_, db := setup(t)
	jc, err := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"k"}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := inbox.New(inbox.Config{DB: db, Jobs: jc})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]inbox.Message{}
	for _, m := range []inbox.Message{
		{Source: "a", MessageID: "b:c"},
		{Source: "a:b", MessageID: "c"},
		{Source: ":a", MessageID: "b"},
		{Source: "a:", MessageID: "b"},
		{Source: "a", MessageID: ":b"},
	} {
		res, id, err := in.Enqueue(ctx, m, jobs.SubmitRequest{Kind: "k"})
		if err != nil || res != inbox.Enqueued {
			t.Fatalf("%+v: %v %v", m, res, err)
		}
		if prev, ok := seen[id.String()]; ok {
			t.Fatalf("%+v and %+v share job %s", prev, m, id)
		}
		seen[id.String()] = m
		if j, err := in.Job(ctx, m.Source, m.MessageID); err != nil || j.ID != id {
			t.Fatalf("job of %+v: %v %v, want %v", m, j.ID, err, id)
		}
	}
	// The documented key of an ordinary source does not change.
	if _, err := jc.GetByKey(ctx, "inbox", "a:b:c"); err != nil {
		t.Fatal(err)
	}
}

// Jobs that earlier versions stored under Source:MessageID for a source
// containing ':' are still found, and only for their own message.
func TestJobFindsKeyFromEarlierVersion(t *testing.T) {
	ctx := t.Context()
	_, db := setup(t)
	jc, err := jobs.NewClient(jobs.Config{DB: db, Kinds: []string{"k"}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := inbox.New(inbox.Config{DB: db, Jobs: jc})
	if err != nil {
		t.Fatal(err)
	}
	old, err := jc.Submit(ctx, jobs.SubmitRequest{Kind: "k", Scope: "inbox", Key: "a:b:c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO durable.inbox_messages (source, message_id, status, execution_id)
		VALUES ('a:b', 'c', 'enqueued', $1)`, old.ID.String()); err != nil {
		t.Fatal(err)
	}
	if j, err := in.Job(ctx, "a:b", "c"); err != nil || j.ID != old.ID {
		t.Fatalf("%v %v, want %v", j.ID, err, old.ID)
	}
	if res, _, err := in.Enqueue(ctx, inbox.Message{Source: "a:b", MessageID: "c"}, jobs.SubmitRequest{Kind: "k"}); err != nil || res != inbox.Duplicate {
		t.Fatalf("redelivery: %v %v", res, err)
	}
	if _, err := in.Job(ctx, "a:b", "other"); !errors.Is(err, durable.ErrNotFound) {
		t.Fatalf("unknown message: %v", err)
	}
}
