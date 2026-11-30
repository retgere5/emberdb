# emberdb, part 4: running SQL

[Part 3](03-sql.md) turned SQL text into a syntax tree. This part makes the
tree do something. By the end of it, emberdb is a SQL database: you can
create tables, insert, select, update and delete rows, all inside the
crash-safe transactions of [part 2](02-durability.md), from Go or from an
interactive shell:

```
$ go run ./cmd/emberdb books.db
emberdb> CREATE TABLE books (id INTEGER PRIMARY KEY, title TEXT NOT NULL, year INTEGER);
OK
emberdb> INSERT INTO books (title, year) VALUES ('SICP', 1985), ('Crafting Interpreters', 2021);
OK (2 rows affected)
emberdb> SELECT * FROM books WHERE year > 1980 ORDER BY year DESC;
+----+-----------------------+------+
| id | title                 | year |
+----+-----------------------+------+
|  2 | Crafting Interpreters | 2021 |
|  1 | SICP                  | 1985 |
+----+-----------------------+------+
(2 rows)
```

The code is in the root package of the module, `emberdb`: about 1,700 lines
with comments, across the catalog, row encoding, expression evaluation, the
planner and the executor. The layers below needed only two small additions: a
way to start a scan at a given key, and a way to ask how large an entry may
be.

## Tables in a key-value store

The storage engine knows one thing: sorted key-value pairs in a B+tree. Tables,
columns and rows have to be mapped onto that.

The schema of every table lives in the same tree, under the key `c` followed by
the table name. It records the columns, their types and constraints, the
table's id, and a counter for automatic keys. There is no in-memory copy of the
catalog. Every statement reads the schema from its own transaction, which turns
out to be the simplest way to get it right: if a transaction creates a table
and then rolls back, the table is gone, with no cache that remembers it.

Rows go under `r`, then the table id as four big-endian bytes, then the row's
primary key. (Indexes, which came later, go under `i`.) All rows of a table therefore sit next to each other in the tree,
in primary key order. A table without a primary key gets a hidden row id, like
SQLite's rowid, and an `INTEGER PRIMARY KEY` that is left out of an INSERT is
numbered from the same counter.

The key encoding has one job: comparing two keys as bytes, which is all the
tree can do, has to give the same answer as comparing the values. For text
that is free, because the key ends with the text's own bytes. Integers need a
little care:

```go
case int64:
	// Flipping the sign bit moves negative numbers below positive ones,
	// and big-endian puts the most significant byte first.
	return binary.BigEndian.AppendUint64(k, uint64(v)^(1<<63))
```

As plain two's complement, -1 is `ff ff ... ff`, which sorts after every
positive number. Flipping the top bit maps the smallest int64 to all zeros and
the largest to all ones, with everything in between in order. A test compares
the byte order of a few hundred random values, plus the edge cases, against
their numeric order.

The value of a row is the list of its column values, each with a tag byte: NULL,
an integer stored as a varint, or text stored as a length and the bytes. A key
and its row have to fit in a third of a page, the limit from part 1, which at
the default page size leaves a little over 1.3 KB per row. A bigger row is
refused with an error that says so.

## Three-valued logic

Evaluating an expression is a recursive walk over the tree, and most of it is
what you would expect. Values are `nil`, `int64` or `string`, and there is no
implicit conversion: comparing a number with a string is an error, not a guess.

The interesting part is NULL. In SQL, NULL means "unknown", and an unknown
value poisons most operations: `NULL + 1` is NULL, and so is `NULL = NULL`.
AND and OR are different, because sometimes one side settles the answer:

```
NULL AND 0  ->  0      (false whatever the unknown is)
NULL AND 1  ->  NULL
NULL OR 1   ->  1      (true whatever the unknown is)
NULL OR 0   ->  NULL
```

emberdb also evaluates AND and OR from left to right and stops early, as
SQLite does:

```go
decides := e.Op == sql.OpOr // the truth value that settles the result
lv, lnull, err := tri(l)
if err != nil {
	return nil, err
}
if !lnull && lv == decides {
	return boolValue(decides), nil
}
```

That is not just an optimisation. It makes a guard like
`WHERE count != 0 AND total / count > 10` safe, because the division never runs
for rows where it would fail. A WHERE clause keeps a row only when its value is
true: false and NULL both drop it.

Where SQLite returns NULL for a division by zero, emberdb returns an error, and
the same goes for integer overflow. Silent NULLs are hard to track down; an
error points straight at the problem.

## The planner

A WHERE clause can be answered by reading every row of the table and testing
each one. That always works, and for small tables it is fine. But rows are
stored in primary key order, so when the WHERE clause pins down the key, most
of that reading is wasted.

The planner looks at the terms joined by AND at the top of the clause, and
picks one of these access paths:

- `id = 5`: a point lookup, one read of the tree;
- `id IN (7, 3, 7)`: a point lookup for each key, in key order and once
  each, so the rows still come out sorted by the key;
- `id >= 10 AND id < 20`, or `id BETWEEN 10 AND 19`: a range scan that
  starts at the first key that can match and stops at the first key past the
  upper bound;
- the same three on a column with an index, which reads the index first and
  then each row it points to, as the next section explains;
- anything else: a scan of the whole table.

It only uses comparisons of the key column itself with a constant, which here
means any expression without column references, so `id = ? + 1` qualifies and
`id + 0 = 5` does not. OR is left alone. `EXPLAIN` shows the choice:

```
emberdb> EXPLAIN SELECT title FROM books WHERE id >= 2 AND id < 10;
+------------------------------------------------------+
| plan                                                 |
+------------------------------------------------------+
| SEARCH books USING PRIMARY KEY (id >= 2 AND id < 10) |
+------------------------------------------------------+
```

The most important design decision here is a negative one: the plan never
decides which rows match. It only decides which rows to look at. The executor
still evaluates the whole WHERE clause on every row the access path yields, so
a range scan that starts a little early or a point lookup that finds the wrong
type of value can cost time, but cannot change which rows come back. What a
plan can change is whether an error shows up at all: in
`WHERE 1 / 0 = 1 AND id = 999`, a point lookup that finds no row never
evaluates the division, while a scan does and fails. Databases generally make
no promise about errors in rows they did not need to read, and emberdb makes
none either.

That makes the planner easy to test. Writing the key as `(id + 0)` hides it
from the planner and forces a scan, without changing what the query means. A
test runs 500 random WHERE clauses over the key both ways, on a table with gaps
in its keys, and requires identical results. It also checks that most of those
queries really did use the key, because a planner that silently falls back to
scanning would pass the comparison every time. When I broke the upper bound on
purpose, so that `id <= n` stopped one row early, the test caught it at once.

Sorting gets a small win from the same fact. Every access path delivers rows in
key order, so `ORDER BY id` needs no sort at all, and with a LIMIT the scan
can stop as soon as it has enough rows.

## Secondary indexes

`CREATE INDEX items_kind ON items (kind)` adds an entry to the same tree for
every row: `i`, the index id, the row's kind, and the row's primary key. The
value of the entry is empty, since everything it has to say is in the key.
Entries with the same kind sit together in primary key order, so finding the
rows of one kind is a short scan of the index followed by a lookup of each
row.

The kind is in the middle of the key now, not at the end, and that changes
the encoding of text. A primary key could end with the text's own bytes, but
here something follows, and the entry for `ab` must not look like the start
of the entries for `abc`. So text gets a terminator, `00 01`, and every zero
byte in it is escaped as `00 FF`. The terminator sorts below anything that
can come after it, so `a` still sorts before `a` followed by a zero byte,
which still sorts before `ab`. A test checks the order of a few hundred
encoded values against the values themselves.

Every INSERT, UPDATE and DELETE keeps the entries in step with the rows, in
the same transaction, and like every statement it checks everything before
it writes anything. A unique index rejects a value that another row has, but not
NULL, which is never equal to anything. An UPDATE drops all the old entries
of its rows before it adds a new one, so `UPDATE t SET n = 3 - n` can make
two rows trade their unique values. The planner prefers one primary key or a
list of them, then one value of an index, then a range of primary keys, then
the other index paths, and EXPLAIN names the index it chose. Rows from an
index come in the order of its values, so an ORDER BY always sorts them.

A test runs a few hundred random inserts, updates and deletes against a
table with two indexes, checks the entries against the rows, and runs every
query twice, once through the index and once written so that it scans.

## Groups and aggregates

`SELECT kind, count(*), max(price) FROM items GROUP BY kind` reads its rows
like any other SELECT, through the access path the planner chose, but
instead of sending each row out, it puts it in a group. A group is keyed by
the values of the GROUP BY expressions, encoded the way rows are, and keeps
two things: its first row, and the state of every aggregate function in the
query, which is a count and the sum, minimum or maximum so far. Once the
scan is over, each group becomes one result row, HAVING drops the groups it
rejects, and ORDER BY and LIMIT work on what is left. EXPLAIN shows the step
as GROUP BY, or AGGREGATE when there is no GROUP BY.

Evaluating a group's results on its first row sounds like a shortcut, and it
is only right because of a check that runs first. Outside an aggregate
function, a query may use a column only inside an expression that matches
one of its GROUP BY expressions. Every row of a group agrees on those, so the
first row gives the same answer as any other. `SELECT kind, price FROM items
GROUP BY kind` is an error, where SQLite would quietly take the price of one
of the rows.

Without GROUP BY, all rows form one group, and that group exists even when
there are no rows: `SELECT count(*) FROM items WHERE id > 100` says 0 instead
of returning nothing. The rest follows SQL. COUNT(x) skips NULLs, SUM, MIN
and MAX of no values are NULL, and a SUM that overflows is an error like
every other overflow. There is no AVG, because emberdb has no fractional
numbers; `sum(x) / count(x)` gives the whole part.

## Statements that fail cleanly

When a statement fails, it should leave the database as it was. Outside an
explicit transaction that comes for free: the statement runs in a transaction
of its own, which is rolled back. Inside `BEGIN ... COMMIT` it does not,
because the transaction has to stay usable after one statement fails, and the
storage layer has no savepoints.

emberdb solves this by never writing before it has checked everything. An
INSERT evaluates all of its rows, checks types, NOT NULL and the size limit,
and looks up every key for duplicates before it writes the first row. UPDATE
and DELETE first collect the rows they will change, compute the new rows and
check them, and only then write. As a bonus, nothing changes the tree while it
is being scanned.

Updates that change primary keys need a moment of thought. Consider
`UPDATE t SET id = id + 1` on ids 1, 2 and 3. Row 1 moves to key 2, which is
taken, but only by a row that is itself moving away. The check is therefore
about where rows end up: no two rows may get the same key, and no row may move
onto a key held by a row that is not being updated. Then all the old keys are
deleted before any of the new ones are written.

## How this compares

Textbook databases run queries with the Volcano model: every operator, scan,
filter, sort, is an iterator with a `Next` method, and pulling a row from the
top of the tree pulls rows up through every operator below. SQLite compiles
each statement to bytecode for a small virtual machine. emberdb does neither.
It walks the syntax tree and collects the result in memory. That is slower for
big results and has no prepared statements, but it is short enough to read in
one sitting, and the access paths still have names you can see in EXPLAIN.

## What it does not do yet

An index covers one column, so a condition on two columns uses at most one
of them to find rows, and a query on a column without an index scans the
table. There are no joins or subqueries, and results are built in memory.
Each of those is a good next step, and some are open issues for anyone who
wants to try.

Next, though, was concurrency: this part serves one goroutine with one
transaction at a time. [Part 5](05-concurrency.md) brings in snapshots, so
that readers no longer wait for writers, and moves BEGIN and COMMIT onto a
`Conn`, a session that each goroutine opens for itself.
