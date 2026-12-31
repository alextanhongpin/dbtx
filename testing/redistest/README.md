# redistest

`redistest` is a testing utility package for working with Redis in Go. It provides helpers to set up and tear down Redis instances for integration tests, ensuring a clean and isolated environment for each test.

## Installation

```bash
go get github.com/alextanhongpin/dbtx/testing/redistest
```

## Usage

Below is an example of how to use the `redistest` package in your tests:

```go
package yourpackage_test

import (
	"context"
	"testing"

	"github.com/alextanhongpin/dbtx/testing/redistest"
)

func TestRedisIntegration(t *testing.T) {
	// Start a Redis instance for testing
	db := redistest.New(t).Client(t)

	// Use the client in your tests
	ctx := context.Background()
	err := db.Set(ctx, "key", "value", 0).Err()
	if err != nil {
		t.Fatalf("failed to set key: %v", err)
	}

	val, err := db.Get(ctx, "key").Result()
	if err != nil {
		t.Fatalf("failed to get key: %v", err)
	}

	if val != "value" {
		t.Fatalf("expected value to be 'value', got '%s'", val)
	}
}
```

## Setting Up Global Test in `main`

You can also set up a global Redis instance for all tests in your package by using the `TestMain` function:

```go
package yourpackage_test

import (
	"context"
	"testing"

	"github.com/alextanhongpin/dbtx/testing/redistest"
)

func TestMain(m *testing.M) {
	// Initialize the global Redis instance
	stop := redistest.Init()
	defer stop()

	// Run tests
	m.Run()
}

func TestGlobalRedis(t *testing.T) {
	// Create a Redis client using the global instance
	db := redistest.Client(t)

	// Use the client in your tests
	ctx := context.Background()
	err := db.Set(ctx, "globalKey", "globalValue", 0).Err()
	if err != nil {
		t.Fatalf("failed to set key: %v", err)
	}

	val, err := db.Get(ctx, "globalKey").Result()
	if err != nil {
		t.Fatalf("failed to get key: %v", err)
	}

	if val != "globalValue" {
		t.Fatalf("expected value to be 'globalValue', got '%s'", val)
	}
}
```

## Features

- Start and stop Redis instances for testing.
- Automatically clean up resources after tests.
- Compatible with `go-redis`.

## License

This package is licensed under the MIT License.

## Requirements and running tests

Requires Go 1.24.2+ and a running Docker daemon (`docker info`). In a new
application module, run `go mod init example.com/redis-example`, install the
dependency above, save either example as `redis_test.go`, and run
`go test -v -count=1 ./...`. Expected result: a passing test. The first run needs
network access for dependencies and the Docker image.

To test this checkout, from the repository root:

```bash
cd testing/redistest
go test -race -count=1 ./...
go vet ./...
```

`New(t)` creates a container per call; `Init` creates a package-wide container
and must run before global `Client(t)` or `Addr()`. Per-test clients and
containers are closed through `t.Cleanup`. For global setup, defer the stop
function before `m.Run()`; calling `os.Exit(m.Run())` would skip that cleanup.

`Options{Image: "redis:latest", Expiry: 10 * time.Minute}` describes the defaults.
Pass an options value to `New` or `Init` to pin the image or increase its expiry.
Ports are assigned dynamically. No local Redis installation is required.

## Interface

- `Init(opts ...Options) func() error`: starts the package-wide container and returns its stop function. `[redistest.go:Init]`
- `Client(t) *redis.Client` and `Addr() string`: use the package-wide container. `[redistest.go:Client]`
- `New(t, opts...) *Instance`: starts a separate container, with methods `Client(t)` and `Addr()`. `[redistest.go:New]`
- `Run(image, expiry) (*RunResult, error)`: starts a container without a `testing.T`. `RunResult` has `Addr` and `Stop`; the caller must call `Stop`. `[redistest.go:Run]`
- `Options`, `NewOptions()` and `(*Options).Merge(opts...)`: image and expiry. `[redistest.go:Options]`

## Invariants

- Only the first `Init` in a process has an effect. Later calls ignore their options and return a stop function that does nothing. `[redistest.go:Init]`
- `Init` panics if the container cannot start; `Client` and `Addr` panic if `Init` has not succeeded. `[redistest.go:Addr]`
- Clients from the package-wide container share one Redis with no flush between tests. Use distinct keys, or `New` for isolation. `[redistest.go:Client]`
- `Merge` applies options in order and skips zero-value fields. `[redistest.go:Options.Merge]`
- The image is split at its first `:`, and `latest` is used if there is none. Registry hosts with a port and digest references are not parsed correctly. `[redistest.go:run]`
- Keep the port bound to `127.0.0.1`: the server has no password. `[redistest.go:run]`
- If Redis does not answer within a minute, `Run` removes the container and returns an error, because the caller gets no `Stop`. `[redistest.go:run]`

## Side Effects

- Pulls the image if absent, then starts a Docker container with a random loopback port. `[redistest.go:run]`
- Asks Docker to stop the container after the expiry. It is not auto-removed, so a container that expires stays on the host until removed by `Stop` or by hand. `[redistest.go:run]`
- `New` and `Client` register `t.Cleanup` functions; a failure to remove the container fails the test. `[redistest.go:New]`
