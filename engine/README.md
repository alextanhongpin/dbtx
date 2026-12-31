# engine

## Overview

Groups modules that open and configure a specific database engine. It has no Go
code of its own. SQLite is the only engine here.

## Subdirectories & Boundaries

- sqlite: [./sqlite/README.md](./sqlite/README.md) - Opens a one-connection SQLite pool with WAL, foreign keys and immediate write transactions, and registers the `json_containment` function. A separate Go module.
