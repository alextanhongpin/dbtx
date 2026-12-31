package sqlite_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/alextanhongpin/dbtx/engine/sqlite"
)

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sqlite.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func TestNew(t *testing.T) {
	t.Run("pragmas", func(t *testing.T) {
		db := newDB(t)
		for pragma, want := range map[string]string{
			"journal_mode": "wal",
			"busy_timeout": "5000",
			"synchronous":  "1", // NORMAL
			"foreign_keys": "1",
			"temp_store":   "2", // MEMORY
			"cache_size":   "-64000",
		} {
			var got string
			if err := db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil {
				t.Errorf("%s: %v", pragma, err)
			} else if got != want {
				t.Errorf("%s: got %s, want %s", pragma, got, want)
			}
		}
		if got := db.Stats().MaxOpenConnections; got != 1 {
			t.Errorf("max open connections: got %d, want 1", got)
		}
	})

	t.Run("empty path", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		db, err := sqlite.New("")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for pragma, want := range map[string]string{
			"busy_timeout": "5000",
			"synchronous":  "1", // NORMAL
			"foreign_keys": "1",
			"temp_store":   "2", // MEMORY
			"cache_size":   "-64000",
		} {
			var got string
			if err := db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil {
				t.Errorf("%s: %v", pragma, err)
			} else if got != want {
				t.Errorf("%s: got %s, want %s", pragma, got, want)
			}
		}
		if _, err := db.Exec(`CREATE TABLE t (id INTEGER)`); err != nil {
			t.Error(err)
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 0 {
			t.Errorf("created %v in the working directory", files)
		}
	})

	t.Run("enforces foreign keys", func(t *testing.T) {
		db := newDB(t)
		if _, err := db.Exec(`
			CREATE TABLE parent (id INTEGER PRIMARY KEY);
			CREATE TABLE child (parent_id INTEGER NOT NULL REFERENCES parent (id));
			INSERT INTO parent (id) VALUES (1);
			INSERT INTO child (parent_id) VALUES (1);
		`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO child (parent_id) VALUES (2)`); err == nil {
			t.Error("want a foreign key violation")
		}
	})

	t.Run("loads sqlite-vec", func(t *testing.T) {
		var version string
		if err := newDB(t).QueryRow("SELECT vec_version()").Scan(&version); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("unreachable path", func(t *testing.T) {
		db, err := sqlite.New(filepath.Join(t.TempDir(), "missing", "test.db"))
		if err == nil {
			db.Close()
			t.Fatal("want an error")
		}
	})
}

func TestJSONContainment(t *testing.T) {
	db := newDB(t)
	for _, tc := range []struct {
		name             string
		superset, subset any
		want             bool
	}{
		{"equal", `{"a":1}`, `{"a":1}`, true},
		{"subset", `{"a":1,"b":"x"}`, `{"b":"x"}`, true},
		{"empty subset", `{"a":1}`, `{}`, true},
		{"missing key", `{"a":1}`, `{"b":1}`, false},
		{"different value", `{"a":1}`, `{"a":2}`, false},
		{"different type", `{"a":1}`, `{"a":"1"}`, false},
		{"superset and subset swapped", `{"a":1}`, `{"a":1,"b":2}`, false},
		{"missing key is not null", `{}`, `{"a":null}`, false},
		{"nested equal", `{"a":{"b":[1,2]},"c":1}`, `{"a":{"b":[1,2]}}`, true},
		// Unlike jsonb @>, only top-level keys are matched partially.
		{"nested subset", `{"a":{"b":1,"c":2}}`, `{"a":{"b":1}}`, false},
		{"blob", []byte(`{"a":1,"b":2}`), []byte(`{"a":1}`), true},
		{"blob and text", []byte(`{"a":1}`), `{"a":2}`, false},
		{"null superset", nil, `{"a":1}`, false},
		{"null subset", `{"a":1}`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			if err := db.QueryRow("SELECT json_containment(?, ?)", tc.superset, tc.subset).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got %t, want %t", got, tc.want)
			}
		})
	}

	for _, args := range [][2]any{
		{`{`, `{}`}, {`{}`, `{`}, {`[]`, `{}`},
		{1, `{}`}, {`{}`, 1}, {1.5, `{}`}, {[]byte(`{`), `{}`},
	} {
		var got bool
		if err := db.QueryRow("SELECT json_containment(?, ?)", args[0], args[1]).Scan(&got); err == nil {
			t.Errorf("json_containment(%v, %v): want an error", args[0], args[1])
		}
	}
}
