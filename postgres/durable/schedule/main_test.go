package schedule_test

import (
	"os"
	"testing"

	"github.com/alextanhongpin/dbtx/postgres/durable/durabletest"
)

// TestMain gives the runnable examples a database (DATABASE_URL), or skips
// them when DURABLE_TEST_DSN is unset.
func TestMain(m *testing.M) { os.Exit(durabletest.Main(m)) }
