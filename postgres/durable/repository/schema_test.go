package repository_test

import (
	"io/fs"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
	"github.com/alextanhongpin/dbtx/postgres/durable/repository"
)

// 0001_init.sql is a copy of schema.sql.
func TestInitMigrationMatchesSchema(t *testing.T) {
	b, err := fs.ReadFile(repository.Migrations, "migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != repository.Schema {
		t.Fatal("migrations/0001_init.sql differs from schema.sql; copy schema.sql over it")
	}
}

// The numbered migrations after 0001 bring a database installed before them
// up to date; reapplying schema.sql alone does not change existing tables.
func TestMigrationsUpgradeInstalledDatabase(t *testing.T) {
	ctx := t.Context()
	db := durabletest.NewDB(t)
	if _, err := db.ExecContext(ctx, `ALTER TABLE durable.executions DROP COLUMN requeue_attempts`); err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(repository.Migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names[1:] {
		b, _ := fs.ReadFile(repository.Migrations, n)
		if _, err := db.ExecContext(ctx, string(b)); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if _, err := db.ExecContext(ctx, `SELECT requeue_attempts FROM durable.executions`); err != nil {
		t.Fatal(err)
	}
}
