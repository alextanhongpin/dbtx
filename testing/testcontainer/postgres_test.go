package testcontainer

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	dockertest "github.com/ory/dockertest/v3"
	"github.com/ory/dockertest/v3/docker"
)

const postgresImage = "postgres:19beta3-alpine3.24"

func newPool(t *testing.T) *dockertest.Pool {
	t.Helper()
	pool, err := dockertest.NewPool("")
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

// uniqueImage returns an image name that only the calling test uses, so that
// its containers can be told apart. It removes both when the test ends.
func uniqueImage(t *testing.T, pool *dockertest.Pool) (repo, image string) {
	t.Helper()
	repo = "dbtx-testcontainer-test-" + strings.ToLower(rand.Text())
	image = repo + ":test"
	t.Cleanup(func() {
		for _, c := range containers(t, pool, image) {
			if err := pool.Client.RemoveContainer(docker.RemoveContainerOptions{ID: c.ID, Force: true, RemoveVolumes: true}); err != nil {
				t.Error(err)
			}
		}
		if err := pool.Client.RemoveImage(image); err != nil {
			t.Error(err)
		}
	})
	return repo, image
}

// tagPostgres makes the PostgreSQL image available under a unique name.
func tagPostgres(t *testing.T, pool *dockertest.Pool) string {
	t.Helper()
	if _, err := pool.Client.InspectImage(postgresImage); err != nil {
		repo, tag, _ := strings.Cut(postgresImage, ":")
		if err := pool.Client.PullImage(docker.PullImageOptions{Repository: repo, Tag: tag}, docker.AuthConfiguration{}); err != nil {
			t.Fatal(err)
		}
	}
	repo, image := uniqueImage(t, pool)
	if err := pool.Client.TagImage(postgresImage, docker.TagImageOptions{Repo: repo, Tag: "test"}); err != nil {
		t.Fatal(err)
	}
	return image
}

func containers(t *testing.T, pool *dockertest.Pool, image string) []docker.APIContainers {
	t.Helper()
	all, err := pool.Client.ListContainers(docker.ListContainersOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	var out []docker.APIContainers
	for _, c := range all {
		if c.Image == image {
			out = append(out, c)
		}
	}
	return out
}

func TestRun(t *testing.T) {
	pool := newPool(t)
	image := tagPostgres(t, pool)
	res, err := Run(image, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cs := containers(t, pool, image)
	if len(cs) != 1 {
		t.Fatalf("got %d containers, want 1", len(cs))
	}

	t.Run("publishes on loopback only", func(t *testing.T) {
		if len(cs[0].Ports) != 1 || cs[0].Ports[0].IP != "127.0.0.1" {
			t.Errorf("got ports %+v", cs[0].Ports)
		}
	})

	t.Run("server uses the non-durable settings", func(t *testing.T) {
		container, ok := pool.ContainerByName(strings.TrimPrefix(cs[0].Names[0], "/"))
		if !ok {
			t.Fatal("container not found")
		}
		for _, setting := range []string{"fsync", "synchronous_commit", "full_page_writes"} {
			var out, errOut bytes.Buffer
			code, err := container.Exec(
				[]string{"psql", "-U", "test", "-d", "test", "-Atc", "SHOW " + setting},
				dockertest.ExecOptions{StdOut: &out, StdErr: &errOut})
			if err != nil || code != 0 {
				t.Fatalf("%s: exit code %d, %v: %s", setting, code, err, errOut.String())
			}
			if got := strings.TrimSpace(out.String()); got != "off" {
				t.Errorf("%s: got %q, want off", setting, got)
			}
		}
	})

	if err := res.Stop(); err != nil {
		t.Error(err)
	}
	if cs := containers(t, pool, image); len(cs) != 0 {
		t.Errorf("Stop left %d containers", len(cs))
	}
}

func TestRunRemovesContainerWhenNotReady(t *testing.T) {
	pool := newPool(t)
	image := tagPostgres(t, pool)
	// The first check fails because the database is still being created.
	if _, err := run(image, 5*time.Minute, time.Nanosecond); err == nil {
		t.Fatal("want an error")
	}
	if cs := containers(t, pool, image); len(cs) != 0 {
		t.Errorf("left %d containers: %s", len(cs), cs[0].Status)
	}
}

func TestRunStopsWaitingWhenContainerExits(t *testing.T) {
	pool := newPool(t)
	base := tagPostgres(t, pool)

	// The PostgreSQL image, but with an entrypoint that exits.
	c, err := pool.Client.CreateContainer(docker.CreateContainerOptions{Config: &docker.Config{Image: base}})
	if err != nil {
		t.Fatal(err)
	}
	repo, image := uniqueImage(t, pool)
	if _, err := pool.Client.CommitContainer(docker.CommitContainerOptions{
		Container: c.ID, Repository: repo, Tag: "test",
		Run: &docker.Config{Entrypoint: []string{"sh", "-c", "sleep 1; exit 1"}},
	}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if _, err := Run(image, 5*time.Minute); err == nil {
		t.Fatal("want an error")
	}
	if d := time.Since(start); d > readyTimeout/2 {
		t.Errorf("took %s to notice that the container exited", d)
	}
	// Docker removes an exited container in the background.
	for deadline := time.Now().Add(10 * time.Second); len(containers(t, pool, image)) != 0; {
		if time.Now().After(deadline) {
			t.Fatal("the exited container was not removed")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
