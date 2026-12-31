package redistest

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	dockertest "github.com/ory/dockertest/v3"
	"github.com/ory/dockertest/v3/docker"
)

// imageWithEntrypoint commits the default Redis image with another entrypoint,
// under a name that only the calling test uses, so that its containers can be
// told apart. It removes the image and any containers left when the test ends.
func imageWithEntrypoint(t *testing.T, pool *dockertest.Pool, entrypoint ...string) string {
	t.Helper()
	// TestMain has started this image, so it is present.
	base, err := pool.Client.CreateContainer(docker.CreateContainerOptions{Config: &docker.Config{Image: NewOptions().Image}})
	if err != nil {
		t.Fatal(err)
	}
	remove := func(id string) {
		if err := pool.Client.RemoveContainer(docker.RemoveContainerOptions{ID: id, Force: true, RemoveVolumes: true}); err != nil {
			t.Error(err)
		}
	}
	defer remove(base.ID)

	repo := "dbtx-redistest-test-" + strings.ToLower(rand.Text())
	image := repo + ":test"
	if _, err := pool.Client.CommitContainer(docker.CommitContainerOptions{
		Container: base.ID, Repository: repo, Tag: "test",
		Run: &docker.Config{Entrypoint: entrypoint},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, c := range containers(t, pool, image) {
			remove(c.ID)
		}
		if err := pool.Client.RemoveImage(image); err != nil {
			t.Error(err)
		}
	})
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

func TestRunRemovesContainerWhenNotReady(t *testing.T) {
	pool, err := dockertest.NewPool("")
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"never answers": "sleep 600",
		"exits":         "exit 1",
	} {
		t.Run(name, func(t *testing.T) {
			image := imageWithEntrypoint(t, pool, "sh", "-c", script)
			_, err := run(image, time.Minute, 2*time.Second)
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), "could not remove") {
				t.Error(err)
			}
			if cs := containers(t, pool, image); len(cs) != 0 {
				t.Errorf("left %d containers: %s", len(cs), cs[0].Status)
			}
		})
	}
}
