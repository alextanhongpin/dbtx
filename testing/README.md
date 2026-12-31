# testing

## Overview

Groups Docker-backed test helpers. It has no Go code of its own. Each directory
is a separate Go module, and all of them need a running Docker daemon.

`dbtest` builds on the `testcontainer` version pinned in its `go.mod`, not on the
sibling directory, so a change to `testcontainer` reaches `dbtest` and its users
only after a release and a version update.

## Subdirectories & Boundaries

- dbtest: [./dbtest/README.md](./dbtest/README.md) - PostgreSQL containers, pools and rollback-only handles for tests.
- redistest: [./redistest/README.md](./redistest/README.md) - Redis containers and go-redis clients for tests.
- testcontainer: [./testcontainer/README.md](./testcontainer/README.md) - Starts one disposable PostgreSQL container and returns its DSN and stop function.
