package keys_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alextanhongpin/dbtx"
	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/keys"
)

// Regression: a failure whose text PostgreSQL rejects (NUL or invalid UTF-8)
// is still recorded, instead of leaving the key in flight.
func TestUnstorableErrorTextStillAborts(t *testing.T) {
	k, err := keys.New(keys.Config{DB: dbtx.New(durabletest.NewDB(t)), MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	req := keys.Request{Scope: "s", Key: "k"}
	fail := func(context.Context) (keys.Response, error) {
		return keys.Response{}, errors.New("remote said: \x00\xff!")
	}
	if _, err := k.Do(t.Context(), req, fail); !errors.Is(err, keys.ErrExhausted) {
		t.Fatalf("got %v, want ErrExhausted", err)
	}
	c, err := k.Begin(t.Context(), req)
	if err != nil || c.State != keys.Exhausted || c.LastError != "remote said: \uFFFD\uFFFD!" {
		t.Fatalf("%+v %v", c, err)
	}
}
