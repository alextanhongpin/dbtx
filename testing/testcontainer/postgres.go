package testcontainer

import (
	"errors"
	"fmt"
	"strings"
	"time"

	dockertest "github.com/ory/dockertest/v3"
	"github.com/ory/dockertest/v3/docker"
)

type RunResult struct {
	DSN  string
	Stop func() error
}

// readyTimeout is how long Run waits for PostgreSQL to accept connections.
const readyTimeout = 120 * time.Second

// Run starts PostgreSQL from image and waits until it accepts connections. The
// caller must call Stop on the result. If Run returns an error, no
// container is left running.
func Run(image string, expiry time.Duration) (*RunResult, error) {
	return run(image, expiry, readyTimeout)
}

func run(image string, expiry, readyTimeout time.Duration) (*RunResult, error) {
	pool, err := dockertest.NewPool("")
	if err != nil {
		return nil, fmt.Errorf("dockertest: could not construct pool: %w", err)
	}

	err = pool.Client.Ping()
	if err != nil {
		return nil, fmt.Errorf("dockertest: could not connect to docker: %w", err)
	}

	repo, tag, ok := strings.Cut(image, ":")
	if !ok {
		tag = "latest"
	}

	// Pulls an image, creates a container based on it and run it.
	resource, err := pool.RunWithOptions(&dockertest.RunOptions{
		Repository: repo,
		Tag:        tag,
		Env: []string{
			"POSTGRES_PASSWORD=123456",
			"POSTGRES_USER=test",
			"POSTGRES_DB=test",
			"listen_addresses = '*'",
		},
		// https://www.postgresql.org/docs/current/non-durability.html
		Cmd: []string{"postgres",
			// No need to flush data to disk.
			"-c", "fsync=off",

			// No need to force WAL writes to disk on every commit.
			"-c", "synchronous_commit=off",

			// No need to guard against partial page writes.
			"-c", "full_page_writes=off",
		},
	}, func(config *docker.HostConfig) {
		// Set AutoRemove to true so that stopped container goes away by itself.
		config.AutoRemove = true
		config.RestartPolicy = docker.RestartPolicy{Name: "no"}
		// Publish on loopback only: dockertest's default publishes every port on
		// all interfaces, exposing this well-known password to the network.
		config.PublishAllPorts = false
		config.PortBindings = map[docker.Port][]docker.PortBinding{
			"5432/tcp": {{HostIP: "127.0.0.1"}},
		}
	})
	if err != nil {
		return nil, fmt.Errorf("dockertest: could not start resources: %w", err)
	}

	hostAndPort := resource.GetHostPort("5432/tcp")
	dsn := fmt.Sprintf("postgres://test:123456@%s/test?sslmode=disable", hostAndPort)

	_ = resource.Expire(uint(expiry.Seconds())) // Tell docker to kill the container after the specified expiry period.

	// Exponential backoff-retry, because the application in the container might
	// not be ready to accept connections yet.
	pool.MaxWait = readyTimeout
	var exited error
	if err := pool.Retry(func() error {
		exitCode, err := resource.Exec([]string{"pg_isready", "-h", "localhost", "-p", "5432", "-U", "test", "-d", "test"}, dockertest.ExecOptions{})
		if err != nil {
			if !isRunning(pool, resource.Container.ID) {
				// It is not restarted, and AutoRemove removes it, so stop retrying.
				exited = fmt.Errorf("dockertest: container exited during startup: %w", err)
				return nil
			}
			return err
		}

		switch exitCode {
		case 0: // Accepting connections.
			return nil
		case 1: // Rejecting connections.
			return errors.New("dockertest: postgres is rejecting connections")
		case 2: // No response.
			return errors.New("dockertest: postgres is not responding")
		default:
			return errors.New("dockertest: unknown exit code")
		}
	}); err != nil {
		err = fmt.Errorf("dockertest: could not connect to docker: %w", err)
		// The caller gets no Stop function, so remove the container here.
		if purgeErr := pool.Purge(resource); purgeErr != nil {
			err = errors.Join(err, fmt.Errorf("dockertest: could not remove container: %w", purgeErr))
		}
		return nil, err
	}
	if exited != nil {
		return nil, exited
	}

	return &RunResult{
		DSN: dsn,
		Stop: func() error {
			return pool.Purge(resource)
		},
	}, nil
}

// isRunning reports false only if the container is known to have stopped.
func isRunning(pool *dockertest.Pool, id string) bool {
	c, err := pool.Client.InspectContainer(id)
	if err != nil {
		var notFound *docker.NoSuchContainer
		return !errors.As(err, &notFound)
	}
	return c.State.Running
}
