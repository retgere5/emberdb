# emberdb

[![CI](https://github.com/retgere5/emberdb/actions/workflows/ci.yml/badge.svg)](https://github.com/retgere5/emberdb/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/retgere5/emberdb.svg)](https://pkg.go.dev/github.com/retgere5/emberdb)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A crash-safe embedded SQL database, written from scratch in Go and built to be
read as much as run. Tables live in a B+tree in a single file, a write-ahead
log makes every commit survive a crash, and a test suite crashes the database
at every single file operation to prove it. No dependencies outside the
standard library.

![An emberdb shell session: create a table, insert rows, select with WHERE and ORDER BY, and EXPLAIN a primary key lookup.](docs/shell.svg)

## Try it

    go install github.com/retgere5/emberdb/cmd/emberdb@latest
    emberdb shop.db

or, from a clone, `go run ./cmd/emberdb shop.db`. Statements end with `;`,
and `.help` lists the shell's commands.

From Go:

    import "github.com/retgere5/emberdb"

    d, err := emberdb.Open("shop.db")
    if err != nil {
        log.Fatal(err)
    }
    defer d.Close()

    _, err = d.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL, price INTEGER)")
    _, err = d.Exec("INSERT INTO items (name, price) VALUES (?, ?)", "lamp", 25)

    res, err := d.Exec("SELECT name, price FROM items WHERE price < ? ORDER BY price", 100)
    for _, row := range res.Rows {
        fmt.Println(row[0], row[1]) // values are nil, int64 or string
    }

## How it works

Each layer comes with an article that walks through its code:

1. [Pages and a B+tree](docs/01-storage.md): the file format, search, splits
   and deletes, and a split bug that hid for months.
2. [Surviving a crash](docs/02-durability.md): the write-ahead log, commit and
   recovery, what to do when fsync fails, and the crash simulator that tests
   all of it.
3. [From SQL text to a tree](docs/03-sql.md): a hand-written lexer and parser,
   precedence climbing, error messages that point at the problem, and a fuzzer
   that checks every parsed statement prints back to itself.
4. [Running SQL](docs/04-executor.md): tables in a key-value store, keys that
   sort like their values, SQL's three-valued logic, a planner that uses the
   primary key, and statements that fail without leaving anything behind.

## What works today

- `CREATE TABLE`, `DROP TABLE`, `INSERT` (several rows at once), `SELECT` with
  `WHERE`, `ORDER BY`, `LIMIT` and `OFFSET`, `UPDATE`, `DELETE`, `EXPLAIN`
- `BEGIN`, `COMMIT` and `ROLLBACK`; outside a transaction every statement
  commits on its own
- `INTEGER` and `TEXT` columns, `PRIMARY KEY` and `NOT NULL`, NULL handled the
  SQL way, and an `INTEGER PRIMARY KEY` that numbers itself when left out
- `||` joins two TEXT values, and case-sensitive `LIKE` and `NOT LIKE` match TEXT patterns
- `?` placeholders for values, so user input never has to be pasted into SQL
- Lookups and range scans on the primary key; other conditions scan the table
- Crash safety: a write-ahead log of full page images, recovery on open,
  checkpoints, and a free list that reuses the pages deletes give back
- An interactive shell with `.tables` and `.schema`
- The key-value store underneath can be used on its own, in `pkg/db`

## Crash safety

- When `COMMIT`, or a statement run outside a transaction, returns without an
  error, its changes survive a crash or a power loss.
- A crash never leaves part of a transaction behind.
- When a commit returns an error, the outcome is unknown until the database is
  reopened. After an I/O error the handle stops working: close it and open the
  database again, which runs recovery. A failed fsync is never retried.
- All of this relies on fsync reaching stable storage. Some disks report
  writes as done while they are still in a volatile cache; no database can be
  crash-safe on those.
- On Windows a directory cannot be synced, so emberdb relies on NTFS to make a
  new file's directory entry durable when the file itself is flushed.
- One process at a time, and one goroutine per database. Nothing enforces
  the first part yet: two processes writing to the same file lose each
  other's commits without an error ([#15](https://github.com/retgere5/emberdb/issues/15)).
  Only one transaction can be open at a time, and its changes are kept in
  memory until it commits.
- The log lives next to the database as `<name>.wal`. Do not delete it after a
  crash, and do not mix the files of different databases.

The crash demo moves money between ten bank accounts, one transaction per
transfer, kills the writer at a random moment, reopens the database, and
checks that every acknowledged transfer is there and the money still adds up:

    go run ./cmd/crashdemo

![A writer process is killed three times; each time recovery keeps every acknowledged transfer and the money still adds up.](docs/crashdemo.svg)

## How it is tested

Besides the unit tests of each layer, a few tests go after the big claims
directly:

- A simulated file system can lose power at any file operation: writes that
  were not synced are lost, kept, or torn, and a new file vanishes unless its
  directory was synced. Random workloads are crashed at every single
  operation in turn, 1,219 crash points under five power-loss models, and the
  reopened database must pass an integrity check, leak no pages, and hold
  exactly the last committed state. A second test crashes again during
  recovery.
- A real writer process is killed at random moments.
- The SQL parser is fuzzed, and everything it accepts must print back as SQL
  that parses to the same tree.
- 500 random queries on the primary key are run twice, once with the planner's
  lookups and once forced to scan, and must return the same rows.

## Roadmap

- [x] Phase 1: pager and B+tree
- [x] Phase 2: write-ahead log, transactions and crash recovery
- [x] Phase 3: SQL frontend (lexer, parser, syntax tree)
- [x] Phase 4: running SQL (catalog, planner, executor, shell)
- [ ] Phase 5: concurrent transactions with MVCC
- [ ] Phase 6: SQL injection seen from the parser, parameterized queries, isolation

## Deliberately out of scope (for now)

- No server; this is embedded, like SQLite
- No secondary indexes, joins, subqueries or aggregate functions yet
- No concurrent transactions or snapshot reads; those come with MVCC
- The file never shrinks: freed pages are reused, not returned
- A row can take up to a third of a page (about 1.3 KB by default)
- No query optimizer beyond the primary key, and only two types

## Contributing

Bug reports, questions and pull requests are welcome. Issues labelled
[good first issue](https://github.com/retgere5/emberdb/labels/good%20first%20issue)
are a good place to start, and [CONTRIBUTING.md](CONTRIBUTING.md) explains how
to run the tests and what a change needs.

## Layout

    *.go               the SQL engine: catalog, encoding, evaluation, planner, executor
    cmd/emberdb        interactive SQL shell
    pkg/sql            SQL lexer, parser and syntax tree
    pkg/db             key-value store: transactions, commit, checkpoints, recovery
    pkg/wal            write-ahead log of full page images
    pkg/btree          B+tree: nodes, split, delete/merge, scan, invariant checks
    pkg/pager          fixed-size page I/O over a file
    pkg/vfs            file system interface the storage layers run on
    internal/crashfs   in-memory file system that simulates crashes, for tests
    internal/bank      bank transfer workload for the kill test and the demo
    cmd/crashdemo      kill-and-recover demo
    docs               one article per phase

## Running the tests

    go test ./... -race

## License

MIT, see [LICENSE](LICENSE).
