package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

const testPassword = "made-up-password"

// runArgs returns everything the command would print for args.
func runArgs(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	flags := flag.NewFlagSet("ab", flag.ContinueOnError)
	flags.SetOutput(&out)
	err := run(flags, args)
	if err == nil {
		t.Fatalf("%q: want an error", args)
	}
	return out.String() + err.Error()
}

func TestUsageDoesNotExposeDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://john:"+testPassword+"@127.0.0.1:5432/dev")
	for _, arg := range []string{"-h", "-unknown"} {
		out := runArgs(t, arg)
		if !strings.Contains(out, "-dsn") {
			t.Errorf("%s: no usage in output: %s", arg, out)
		}
		if strings.Contains(out, testPassword) {
			t.Errorf("%s: output has the password: %s", arg, out)
		}
	}
}

func TestInvalidDSNIsNotExposed(t *testing.T) {
	dsn := "postgres://john:" + testPassword + "@[invalid"
	t.Run("DATABASE_URL", func(t *testing.T) {
		t.Setenv("DATABASE_URL", dsn)
		if out := runArgs(t); !strings.Contains(out, "DSN") || strings.Contains(out, testPassword) {
			t.Error(out)
		}
	})
	t.Run("flag", func(t *testing.T) {
		if out := runArgs(t, "-dsn", dsn); !strings.Contains(out, "DSN") || strings.Contains(out, testPassword) {
			t.Error(out)
		}
	})
}

func TestDSNSource(t *testing.T) {
	// Nothing listens on port 1, so the error names the host that was dialed.
	t.Setenv("DATABASE_URL", "postgres://john@127.0.0.1:1/dev?sslmode=disable")
	if out := runArgs(t); !strings.Contains(out, "127.0.0.1:1") {
		t.Errorf("DATABASE_URL not used: %s", out)
	}
	if out := runArgs(t, "-dsn", "postgres://john@127.0.0.2:1/dev?sslmode=disable"); !strings.Contains(out, "127.0.0.2:1") {
		t.Errorf("-dsn does not override DATABASE_URL: %s", out)
	}
	t.Setenv("DATABASE_URL", "")
	if out := runArgs(t); !strings.Contains(out, "set DATABASE_URL") {
		t.Errorf("missing DSN: %s", out)
	}
}
