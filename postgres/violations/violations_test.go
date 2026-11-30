package violations_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/violations"
	"github.com/lib/pq"
)

func TestIs(t *testing.T) {
	predicates := []struct {
		name string
		code string
		is   func(error) bool
	}{
		{"integrity constraint", "23000", violations.IsIntegrityConstraint},
		{"restrict", "23001", violations.IsRestrict},
		{"not null", "23502", violations.IsNotNull},
		{"foreign key", "23503", violations.IsForeignKey},
		{"unique", "23505", violations.IsUnique},
		{"check", "23514", violations.IsCheck},
		{"exclusion", "23P01", violations.IsExclusion},
		{"trigger exception", violations.TriggerException, violations.IsTriggerException},
	}

	for _, p := range predicates {
		t.Run(p.name, func(t *testing.T) {
			// Each predicate must match its own code and no other.
			for _, other := range predicates {
				err := error(&pq.Error{Code: pq.ErrorCode(other.code)})
				want := other.code == p.code
				if got := p.is(err); got != want {
					t.Errorf("code %s: got %t, want %t", other.code, got, want)
				}
				if got := p.is(fmt.Errorf("insert: %w", err)); got != want {
					t.Errorf("wrapped code %s: got %t, want %t", other.code, got, want)
				}
			}

			if p.is(nil) {
				t.Error("nil error must not match")
			}
			if p.is(errors.New(p.code)) {
				t.Error("non-postgres error must not match")
			}
		})
	}
}

func TestAs(t *testing.T) {
	want := &pq.Error{Code: violations.Unique, Constraint: "users_email_key"}
	for _, err := range []error{
		want,
		fmt.Errorf("insert: %w", want),
		errors.Join(errors.New("rollback failed"), want),
	} {
		if got, ok := violations.As(err); !ok || got != want {
			t.Errorf("As(%v) = %v, %t", err, got, ok)
		}
	}

	for _, err := range []error{nil, errors.New("bad")} {
		if got, ok := violations.As(err); ok || got != nil {
			t.Errorf("As(%v) = %v, %t; want nil, false", err, got, ok)
		}
	}
}
