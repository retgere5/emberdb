# emberdb

[![CI](https://github.com/retgere5/emberdb/actions/workflows/ci.yml/badge.svg)](https://github.com/retgere5/emberdb/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/retgere5/emberdb.svg)](https://pkg.go.dev/github.com/retgere5/emberdb)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A crash-safe embedded SQL database, written from scratch in Go and built to be
read as much as run. Tables live in a B+tree in a single file. A write-ahead
log makes every commit survive a crash, and keeps the older versions of pages
that let readers see a consistent snapshot without waiting for a writer. A
test suite crashes the database at every single file operation to prove it.
No dependencies outside the standard library.

[![The playground after a power cut. The blocks of both files that are safe still glow, the last one is torn, and a breaker waits to be turned back on.](cmd/playground/web/card.jpg)](https://retgere5.github.io/emberdb/)

**[Cut the power on it in your browser.](https://retgere5.github.io/emberdb/)** The page runs
emberdb itself, compiled to WebAssembly, and lets you hit the breaker in the
middle of a write.

## Try it

    go install github.com/retgere5/emberdb/cmd/emberdb@latest
    emberdb shop.db

or, from a clone, `go run ./cmd/emberdb shop.db`. Statements end with `;`,
and `.help` lists the shell's commands.

![An emberdb shell session: create a table, insert rows, select with WHERE and ORDER BY, and EXPLAIN a primary key lookup.](docs/shell.svg)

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

A `DB` can be shared by any number of goroutines. A transaction that spans
several statements runs on a `Conn`, one per goroutine:

    c := d.Conn()
    defer c.Close()
    _, err = c.Exec("BEGIN")
    _, err = c.Exec("UPDATE items SET price = price - 5 WHERE name = ?", "lamp")
    _, err = c.Exec("COMMIT")

If another transaction committed after `BEGIN`, the first statement that
writes fails with `emberdb.ErrConflict`: roll back and try again.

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
   sort like their values, SQL's three-valued logic, a planner that uses keys
   and indexes, and statements that fail without leaving anything behind.
5. [Readers that never wait](docs/05-concurrency.md): snapshots served from the
   write-ahead log, checkpoints that wait for the oldest reader, one writer at
   a time, and the conflicts that keep transactions serializable.
6. [Input you did not write](docs/06-security.md): SQL injection as the parser
   sees it, why a parameter cannot do the same, requests that race each other,
   and database files that someone has tampered with.

## What works today

- `CREATE TABLE [IF NOT EXISTS]`, `DROP TABLE [IF EXISTS]`, `INSERT` (several
  rows at once), `SELECT` with `WHERE`, `ORDER BY`, `LIMIT` and `OFFSET`,
  `UPDATE`, `DELETE`, `EXPLAIN`
- `count`, `sum`, `min` and `max`, with `GROUP BY` and `HAVING`, and the
  functions `length`, `lower`, `upper`, `trim`, `ltrim`, `rtrim`, `instr`,
  `replace`, `substr`, `abs` and `coalesce`.
  `trim(text)` removes spaces from both ends; `ltrim(text)` and `rtrim(text)`
  remove them from the left or right only. Other whitespace is kept.
  `instr(text, part)` gives the first matching character position (starting
  at 1), or 0 if there is no match.
  `replace(text, old, new)` replaces every non-overlapping match of `old`
  with `new`, case-sensitively. An empty `old` leaves the text unchanged. One
  call can make a text at most 1 MB longer.
  `substr(text, start[, count])` counts characters from 1, or from the
  right for a negative start. Without a count it returns the rest of the
  text; a negative count takes characters just before the start.
- `CREATE [UNIQUE] INDEX` and `DROP INDEX`, on one column
- `BEGIN`, `COMMIT` and `ROLLBACK` on a `Conn`; outside a transaction every
  statement commits on its own
- Snapshot reads: a read sees the database as the last commit before it began
  left it, and never waits; write transactions take turns, and every
  transaction behaves as if it ran alone
- `INTEGER` and `TEXT` columns, `PRIMARY KEY` and `NOT NULL`, NULL handled the
  SQL way, and an `INTEGER PRIMARY KEY` that numbers itself when left out
- `||` joins TEXT values, and `LIKE` and `NOT LIKE` match them against a
  pattern, case-sensitively
- `IN (...)` and `BETWEEN ... AND ...`, and their `NOT` forms, with SQL's NULL
  rules
- `?` placeholders for values, so user input never has to be pasted into SQL
- Lookups and range scans on the primary key and on indexed columns,
  including `IN` and `BETWEEN`; other conditions scan the table
- A cache of the pages used last, 8 MB of them by default; `OpenWith` takes
  this and other options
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
- One process at a time; inside it, any number of goroutines. `Open` locks
  the database file, so a second `Open` of it, from another process or the
  same one, fails with `ErrLocked` until the first is closed. The lock is
  `flock` on Linux, macOS and the BSDs and `LockFileEx` on Windows; other
  systems get no lock. One write transaction is open at a time, and its
  changes are kept in memory until it commits. A read transaction that stays
  open keeps the log from starting over, so the log grows until it ends.
- The log lives next to the database as `<name>.wal`. Do not delete it after a
  crash, and do not mix the files of different databases.

The crash demo moves money between ten bank accounts, one transaction per
transfer, kills the writer at a random moment, reopens the database, and
checks that every acknowledged transfer is there and the money still adds up:

    go run ./cmd/crashdemo

![A writer process is killed three times; each time recovery keeps every acknowledged transfer and the money still adds up.](docs/crashdemo.svg)

## Untrusted input

- Values belong in `?` parameters. They never pass through the parser, so
  nothing in them can change the statement. To see the difference for any
  string:

      go run ./cmd/injectdemo "ada' OR 'x' = 'x"

- A transaction that checks something and then acts on it is safe against
  another one doing the same: the second fails with `ErrConflict`.
- A damaged or doctored database file gives errors, not a crash. That is not
  the same as noticing every change: pages in the database file have no
  checksums, nothing is encrypted, and there are no users or permissions.

## How it is tested

Besides the unit tests of each layer, a few tests go after the big claims
directly:

- A simulated file system can lose power at any file operation: writes that
  were not synced are lost, kept, or torn, and a new file vanishes unless its
  directory was synced. Random workloads are crashed at every single
  operation in turn, 888 crash points under five power-loss models, and 725
  more while a reader holds an old snapshot. The reopened database must pass
  an integrity check, leak no pages, and hold exactly the last committed
  state. A second test crashes again during recovery.
- A real writer process is killed at random moments.
- Writer goroutines move money between accounts while reader goroutines
  check that every snapshot adds up, under the race detector in CI.
- The SQL parser is fuzzed, and everything it accepts must print back as SQL
  that parses to the same tree. The code that reads B+tree pages and the log
  is fuzzed too, and so are whole databases with damaged pages, schemas and
  rows: whatever the bytes, the answer is an error, never a panic or a loop
  without end.
- 500 random queries on the primary key are run twice, once with the planner's
  lookups and once forced to scan, and must return the same rows.

## Roadmap

- [x] Phase 1: pager and B+tree
- [x] Phase 2: write-ahead log, transactions and crash recovery
- [x] Phase 3: SQL frontend (lexer, parser, syntax tree)
- [x] Phase 4: running SQL (catalog, planner, executor, shell)
- [x] Phase 5: snapshot reads and concurrent readers (MVCC)
- [x] Phase 6: injection seen from the parser, races, and damaged files

## Deliberately out of scope (for now)

- No server; this is embedded, like SQLite
- No joins or subqueries yet, and an index covers one column
- No concurrent writers: write transactions take turns
- The file never shrinks: freed pages are reused, not returned
- A row can take up to a third of a page (about 1.3 KB by default)
- No cost-based optimizer: a few fixed rules choose between the keys and
  indexes a query could use
- Only two types, `INTEGER` and `TEXT`

## Contributing

Bug reports, questions and pull requests are welcome. Issues labelled
[good first issue](https://github.com/retgere5/emberdb/labels/good%20first%20issue)
are a good place to start, and [CONTRIBUTING.md](CONTRIBUTING.md) explains how
to run the tests and what a change needs.

## Layout

    *.go                 the SQL engine: catalog, encoding, evaluation, planner, executor
    cmd/emberdb          interactive SQL shell
    cmd/playground       the page that runs emberdb in the browser
    pkg/sql              SQL lexer, parser and syntax tree
    pkg/db               key-value store: transactions, commit, checkpoints, recovery
    pkg/wal              write-ahead log of full page images
    pkg/btree            B+tree: nodes, split, delete/merge, scan, invariant checks
    pkg/pager            fixed-size page I/O over a file
    pkg/vfs              file system interface the storage layers run on
    internal/crashfs     in-memory file system that simulates crashes, for tests
    internal/bank        bank transfer workload for the kill test and the demo
    internal/playground  what happens behind that page: a bank, a slow disk, power cuts
    cmd/crashdemo        kill-and-recover demo
    cmd/injectdemo       SQL injection, as the parser reads it
    docs                 one article per phase

## Running the tests

    go test ./... -race

## License

MIT, see [LICENSE](LICENSE).
