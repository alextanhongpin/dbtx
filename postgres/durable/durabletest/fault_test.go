package durabletest_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
)

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func insertTwo(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (1)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO t VALUES (2) -- second`); err != nil {
		return err
	}
	return tx.Commit()
}

func TestFaultDriver(t *testing.T) {
	ctx := t.Context()
	db, faults := durabletest.NewFaultDB(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}

	// Killed between statements: the open transaction rolls back.
	kill := faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "-- second", Action: durabletest.KillBefore})
	if err := insertTwo(ctx, db); !errors.Is(err, durabletest.ErrInjected) {
		t.Fatalf("want injected error, got %v", err)
	}
	if kill.Fired() != 1 || count(t, db) != 0 {
		t.Fatalf("fired=%d rows=%d", kill.Fired(), count(t, db))
	}

	// Lost reply to a statement inside a transaction: still rolled back.
	faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "-- second", Action: durabletest.LoseReply})
	if err := insertTwo(ctx, db); !errors.Is(err, durabletest.ErrInjected) || count(t, db) != 0 {
		t.Fatalf("err=%v rows=%d", err, count(t, db))
	}

	// Lost COMMIT acknowledgement: the caller sees an error, the server
	// committed.
	ack := faults.Arm(durabletest.Rule{Point: durabletest.Commit, Match: "-- second", Action: durabletest.LoseReply})
	if err := insertTwo(ctx, db); !errors.Is(err, durabletest.ErrInjected) || count(t, db) != 2 {
		t.Fatalf("err=%v rows=%d", err, count(t, db))
	}
	select {
	case <-ack.FiredC():
	default:
		t.Fatal("FiredC not closed")
	}

	// Rules fire once by default; the pool replaces dropped connections.
	if _, err := db.ExecContext(ctx, `DELETE FROM t`); err != nil {
		t.Fatal(err)
	}
	if err := insertTwo(ctx, db); err != nil || count(t, db) != 2 {
		t.Fatalf("err=%v rows=%d", err, count(t, db))
	}
	if faults.Kills() != 3 {
		t.Fatalf("kills=%d", faults.Kills())
	}

	// Lost reply outside a transaction: the statement ran.
	faults.Arm(durabletest.Rule{Point: durabletest.Statement, Match: "DELETE", Action: durabletest.LoseReply, Times: -1,
		Where: func(c durabletest.Call) bool { return !c.InTx }})
	if _, err := db.ExecContext(ctx, `DELETE FROM t`); !errors.Is(err, durabletest.ErrInjected) || count(t, db) != 0 {
		t.Fatalf("err=%v rows=%d", err, count(t, db))
	}
	faults.Reset()
	if _, err := db.ExecContext(ctx, `DELETE FROM t`); err != nil {
		t.Fatal(err)
	}
}
