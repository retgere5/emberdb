package emberdb

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/retgere5/emberdb/pkg/db"
)

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// TestIndexValueOrder checks that encoded index values sort like the values
// and read back whole, with more key after them.
func TestIndexValueOrder(t *testing.T) {
	vals := []interface{}{nil, int64(math.MinInt64), int64(-1), int64(0), int64(1), int64(math.MaxInt64),
		"", "\x00", "\x00\x00", "\x00\x01", "a", "a\x00", "a\x00b", "a\x01", "ab", "b", "\xff", "\xff\xff"}
	rng := rand.New(rand.NewSource(2))
	for i := 0; i < 300; i++ {
		if rng.Intn(3) == 0 {
			vals = append(vals, rng.Int63()-rng.Int63())
			continue
		}
		b := make([]byte, rng.Intn(4))
		for j := range b {
			b[j] = []byte{0, 1, 'a', 0xff}[rng.Intn(4)]
		}
		vals = append(vals, string(b))
	}
	for _, a := range vals {
		ea := appendIndexValue(nil, a)
		got, n, err := readIndexValue(append(ea, "rest"...))
		if err != nil || n != len(ea) || got != a {
			t.Fatalf("reading back %#v: %#v, %d, %v", a, got, n, err)
		}
		for _, b := range vals {
			if c := bytes.Compare(ea, appendIndexValue(nil, b)); sign(c) != sign(orderValues(a, b)) {
				t.Fatalf("%#v and %#v encode in the wrong order", a, b)
			}
		}
	}
	for _, bad := range [][]byte{{}, {9}, {tagInt, 1, 2}, {tagText, 'a'}, {tagText, 0, 7}, {tagText, 0}} {
		if _, _, err := readIndexValue(bad); err == nil {
			t.Errorf("readIndexValue(%q) took damaged input", bad)
		}
	}
}

func setupIndexed(t *testing.T, d execer) {
	t.Helper()
	mustExec(t, d, "CREATE TABLE people (id INTEGER PRIMARY KEY, name TEXT, age INTEGER)")
	mustExec(t, d, "INSERT INTO people VALUES (1, 'ada', 36), (2, 'grace', 45), (3, 'linus', NULL), (4, 'ada', 28), (5, NULL, 36)")
	mustExec(t, d, "CREATE INDEX people_name ON people (name)")
	mustExec(t, d, "CREATE INDEX people_age ON people (age)")
}

// checkIndexes checks that the entries of every index of a table are
// exactly the ones its rows call for.
func checkIndexes(t *testing.T, d *DB, name string) {
	t.Helper()
	err := d.kv.View(func(tx *db.Tx) error {
		tb, err := getTable(tx, name)
		if err != nil {
			return err
		}
		x := &executor{tx: tx}
		var want []string
		if err := x.scan(tb, tablePrefix(tb.id), func(key []byte, row []interface{}) (bool, error) {
			for _, ix := range tb.indexes {
				want = append(want, string(indexKey(ix, row[ix.col], key)))
			}
			return true, nil
		}); err != nil {
			return err
		}
		var got []string
		for _, ix := range tb.indexes {
			p := indexPrefix(ix.id)
			if err := tx.ScanFrom(p, func(k, _ []byte) bool {
				if !bytes.HasPrefix(k, p) {
					return false
				}
				got = append(got, string(k))
				return true
			}); err != nil {
				return err
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			return fmt.Errorf("table %s has %d index entries that do not match the %d its rows call for", name, len(got), len(want))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// indexEntryCount counts every index entry in the database.
func indexEntryCount(t *testing.T, d *DB) int {
	t.Helper()
	n := 0
	err := d.kv.View(func(tx *db.Tx) error {
		return tx.ScanFrom([]byte{prefixIndex}, func(k, _ []byte) bool {
			if len(k) == 0 || k[0] != prefixIndex {
				return false
			}
			n++
			return true
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestIndexLookups(t *testing.T) {
	d, _ := openSQL(t)
	setupIndexed(t, d)
	for _, c := range []struct{ q, plan, rows string }{
		{"SELECT id FROM people WHERE name = 'ada'", "SEARCH people USING INDEX people_name (name = 'ada')", "1, 4"},
		{"SELECT id FROM people WHERE 'grace' = name", "SEARCH people USING INDEX people_name (name = 'grace')", "2"},
		{"SELECT name FROM people WHERE name > 'b'", "SEARCH people USING INDEX people_name (name > 'b')", "grace, linus"},
		{"SELECT id FROM people WHERE age > 30", "SEARCH people USING INDEX people_age (age > 30)", "1, 5, 2"},
		{"SELECT id FROM people WHERE age BETWEEN 28 AND 36", "SEARCH people USING INDEX people_age (age >= 28 AND age <= 36)", "4, 1, 5"},
		{"SELECT id FROM people WHERE age IN (45, 28, 45)", "SEARCH people USING INDEX people_age (age IN (45, 28, 45))", "4, 2"},
		{"SELECT id FROM people WHERE age < 40 ORDER BY id", "SEARCH people USING INDEX people_age (age < 40); SORT", "1, 4, 5"},
		{"SELECT id FROM people WHERE name = 'ada' AND age = 28", "SEARCH people USING INDEX people_name (name = 'ada')", "4"},
		{"SELECT id FROM people WHERE id > 2 AND name = 'ada'", "SEARCH people USING INDEX people_name (name = 'ada')", "4"},
		{"SELECT id FROM people WHERE id = 1 AND name = 'ada'", "SEARCH people USING PRIMARY KEY (id = 1)", "1"},
		{"SELECT id FROM people WHERE name IS NULL", "SCAN people", "5"},
		{"SELECT id FROM people WHERE name = NULL", "SEARCH people USING INDEX people_name (name = NULL)", ""},
		{"SELECT id FROM people WHERE age + 0 = 36", "SCAN people", "1, 5"},
		{"SELECT count(*) FROM people WHERE age >= 36", "SEARCH people USING INDEX people_age (age >= 36); AGGREGATE", "3"},
	} {
		if got := explain(t, d, c.q); got != c.plan {
			t.Errorf("EXPLAIN %s\n got  %s\n want %s", c.q, got, c.plan)
		}
		if got := query(t, d, c.q); got != c.rows {
			t.Errorf("%s\n got  %s\n want %s", c.q, got, c.rows)
		}
	}
	if got := explain(t, d, "DELETE FROM people WHERE age = 45"); got != "SEARCH people USING INDEX people_age (age = 45)" {
		t.Errorf("EXPLAIN DELETE: %s", got)
	}
	checkErrors(t, d, []struct{ q, want string }{
		{"SELECT id FROM people WHERE age = 'x'", "cannot compare INTEGER with TEXT"},
	})
}

func TestUniqueIndex(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE u (id INTEGER PRIMARY KEY, email TEXT)")
	mustExec(t, d, "CREATE UNIQUE INDEX u_email ON u (email)")
	mustExec(t, d, "INSERT INTO u VALUES (1, 'a'), (2, 'b'), (3, NULL), (4, NULL)")
	checkErrors(t, d, []struct{ q, want string }{
		{"INSERT INTO u VALUES (5, 'a')", "UNIQUE constraint failed: u.email"},
		{"INSERT INTO u VALUES (5, 'c'), (6, 'c')", "UNIQUE constraint failed: u.email"},
		{"UPDATE u SET email = 'b' WHERE id = 1", "UNIQUE constraint failed: u.email"},
		{"UPDATE u SET email = 'z' WHERE id < 3", "UNIQUE constraint failed: u.email"},
	})
	if got := query(t, d, "SELECT id, email FROM u"); got != "1|a, 2|b, 3|NULL, 4|NULL" {
		t.Fatalf("after the failed statements: %s", got)
	}
	// A row can change its key and keep its value.
	mustExec(t, d, "UPDATE u SET id = 10 WHERE id = 1")
	checkIndexes(t, d, "u")

	// Values may trade places in one statement.
	mustExec(t, d, "CREATE TABLE v (id INTEGER PRIMARY KEY, n INTEGER)")
	mustExec(t, d, "CREATE UNIQUE INDEX v_n ON v (n)")
	mustExec(t, d, "INSERT INTO v VALUES (1, 1), (2, 2)")
	mustExec(t, d, "UPDATE v SET n = 3 - n")
	if got := query(t, d, "SELECT id, n FROM v"); got != "1|2, 2|1" {
		t.Fatalf("after the swap: %s", got)
	}
	checkIndexes(t, d, "v")

	// A unique index cannot be built over duplicates, and trying leaves
	// nothing behind.
	mustExec(t, d, "CREATE TABLE dup (n INTEGER)")
	mustExec(t, d, "INSERT INTO dup VALUES (1), (2), (1)")
	before := indexEntryCount(t, d)
	checkErrors(t, d, []struct{ q, want string }{
		{"CREATE UNIQUE INDEX dup_n ON dup (n)", "UNIQUE constraint failed: dup.n"},
	})
	if n := indexEntryCount(t, d); n != before {
		t.Fatalf("the failed CREATE UNIQUE INDEX left %d entries", n-before)
	}
	mustExec(t, d, "CREATE INDEX dup_n ON dup (n)")
	checkIndexes(t, d, "dup")
}

func TestIndexDDL(t *testing.T) {
	d, path := openSQL(t)
	setupIndexed(t, d)
	checkErrors(t, d, []struct{ q, want string }{
		{"CREATE INDEX people_name ON people (age)", "index people_name already exists"},
		{"CREATE INDEX i ON nosuch (a)", "no such table: nosuch"},
		{"CREATE INDEX i ON people (nosuch)", "no such column: nosuch"},
		{"DROP INDEX nosuch", "no such index: nosuch"},
	})
	mustExec(t, d, "CREATE INDEX IF NOT EXISTS people_name ON people (age)")
	mustExec(t, d, "DROP INDEX IF EXISTS nosuch")
	want := "CREATE TABLE people (id INTEGER PRIMARY KEY, name TEXT, age INTEGER);\n" +
		"CREATE INDEX people_name ON people (name);\n" +
		"CREATE INDEX people_age ON people (age)"
	if s, err := d.Schema("people"); err != nil || s != want {
		t.Fatalf("Schema = %q, %v", s, err)
	}
	mustExec(t, d, "DROP INDEX people_age")
	if got := explain(t, d, "SELECT id FROM people WHERE age = 36"); got != "SCAN people" {
		t.Fatalf("after DROP INDEX: %s", got)
	}

	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := explain(t, d, "SELECT id FROM people WHERE name = 'ada'"); got != "SEARCH people USING INDEX people_name (name = 'ada')" {
		t.Fatalf("after reopening: %s", got)
	}
	if got := query(t, d, "SELECT id FROM people WHERE name = 'ada'"); got != "1, 4" {
		t.Fatalf("after reopening: %s", got)
	}
	checkIndexes(t, d, "people")

	mustExec(t, d, "DROP TABLE people")
	if n := indexEntryCount(t, d); n != 0 {
		t.Fatalf("DROP TABLE left %d index entries", n)
	}
	setupIndexed(t, d) // the names are free again
	checkIndexes(t, d, "people")
}

func TestIndexInTransaction(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "CREATE INDEX users_age ON users (age)")
	if got := query(t, c, "SELECT id FROM users WHERE age = 36"); got != "1" {
		t.Fatalf("in the transaction: %s", got)
	}
	mustExec(t, c, "ROLLBACK")
	if got := explain(t, d, "SELECT id FROM users WHERE age = 36"); got != "SCAN users" {
		t.Fatalf("after ROLLBACK: %s", got)
	}
	mustExec(t, d, "CREATE INDEX users_age ON users (age)")
	checkIndexes(t, d, "users")
}

// TestIndexMatchesScan runs random inserts, updates and deletes on a table
// with two indexes, checks the entries against the rows as it goes, and
// compares queries that use an index with the same queries written so that
// they scan.
func TestIndexMatchesScan(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE r (id INTEGER PRIMARY KEY, a INTEGER, b TEXT)")
	mustExec(t, d, "CREATE INDEX r_a ON r (a)")
	mustExec(t, d, "CREATE UNIQUE INDEX r_b ON r (b)")
	rng := rand.New(rand.NewSource(8))
	num := func() interface{} {
		if rng.Intn(5) == 0 {
			return nil
		}
		return int64(rng.Intn(20) - 5)
	}
	text := func() interface{} {
		if rng.Intn(4) == 0 {
			return nil
		}
		return fmt.Sprintf("k%d", rng.Intn(60))
	}
	expected := func(err error) {
		t.Helper()
		if err != nil && !strings.HasPrefix(err.Error(), "UNIQUE constraint failed") && !strings.HasPrefix(err.Error(), "duplicate primary key") {
			t.Fatal(err)
		}
	}
	searches := 0
	for step := 0; step < 600; step++ {
		id := rng.Intn(80)
		var err error
		switch rng.Intn(5) {
		case 0, 1:
			_, err = d.Exec("INSERT INTO r VALUES (?, ?, ?)", id, num(), text())
		case 2:
			_, err = d.Exec("UPDATE r SET a = ?, b = ? WHERE id = ?", num(), text(), id)
		case 3:
			_, err = d.Exec("UPDATE r SET id = ? WHERE id = ?", rng.Intn(80), id)
		case 4:
			_, err = d.Exec("DELETE FROM r WHERE id BETWEEN ? AND ?", id, id+rng.Intn(5))
		}
		expected(err)
		if step%25 == 0 {
			checkIndexes(t, d, "r")
		}
		n := rng.Intn(20) - 5
		k := fmt.Sprintf("'k%d'", rng.Intn(60))
		for _, c := range []struct{ cond, col, scan string }{
			{fmt.Sprintf("%%s = %d", n), "a", "(a + 0)"},
			{fmt.Sprintf("%%s > %d", n), "a", "(a + 0)"},
			{fmt.Sprintf("%%s BETWEEN %d AND %d", n, n+rng.Intn(8)), "a", "(a + 0)"},
			{fmt.Sprintf("%%s IN (%d, %d, %d)", n, n+1, n+7), "a", "(a + 0)"},
			{"%s = " + k, "b", "(b || '')"},
			{"%s <= " + k, "b", "(b || '')"},
		} {
			planned := "SELECT id, a, b FROM r WHERE " + fmt.Sprintf(c.cond, c.col) + " ORDER BY id"
			scanned := "SELECT id, a, b FROM r WHERE " + fmt.Sprintf(c.cond, c.scan) + " ORDER BY id"
			if got, want := query(t, d, planned), query(t, d, scanned); got != want {
				t.Fatalf("step %d: %s\n planned %s\n scanned %s", step, planned, got, want)
			}
			if strings.Contains(explain(t, d, planned), "USING INDEX") {
				searches++
			}
		}
	}
	checkIndexes(t, d, "r")
	if searches < 3000 {
		t.Fatalf("only %d of 3600 queries used an index", searches)
	}
}
