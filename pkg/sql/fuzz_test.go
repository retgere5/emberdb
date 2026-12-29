package sql

import (
	"strings"
	"testing"
)

// validInputs are statements the parser must accept. The round-trip test and
// the fuzz corpus both use them.
var validInputs = []string{
	"SELECT 'a' || 'b' = 'ab'",
	"CREATE TABLE If NOT Exists t (a INTEGER)",
	"DROP TABLE IF EXISTS t",
	"CREATE TABLE if (a INTEGER)",
	"CREATE INDEX i ON t (a)",
	"CREATE UNIQUE INDEX IF NOT EXISTS i ON t (a)",
	"DROP INDEX IF EXISTS i",
	"CREATE INDEX index ON on (unique)",
	"SELECT count(*), sum(a), min(b), max(c) FROM t",
	"SELECT a, count(*) FROM t WHERE b > 1 GROUP BY a, b HAVING count(*) > 1 ORDER BY 2 LIMIT 5",
	"SELECT coalesce(lower(a), upper(b), 'x'), abs(-1), length('ab')",
	"SELECT count, group FROM t GROUP BY group",
	"SELECT a FROM t WHERE a IN (1, ?, 'x') AND b NOT IN (c)",
	"SELECT a BETWEEN 1 AND 2 AND b NOT BETWEEN -1 AND c + 1",
	"SELECT in, between FROM t WHERE in IN (between) AND between BETWEEN in AND in",
	"SELECT 1 + 2 * 3",
	"SELECT (1 + 2) * 3",
	"SELECT 1 - 2 - 3",
	"SELECT -a * b",
	"SELECT a OR b AND c",
	"SELECT NOT a = b",
	"SELECT a = 1 AND b <> 2",
	"SELECT a IS NOT NULL OR b IS NULL",
	"SELECT 7 % 3 / 2",
	"SELECT NOT NOT a",
	"SELECT - - 1",
	"SELECT a + 1 IS NULL",
	"SELECT a = b IS NULL",
	"SELECT NOT a IS NULL",
	"SELECT (1 < 2) < 3",
	"select * from Users where id >= ? and name = ? order by name desc, id limit ? offset 3",
	"SELECT a AS x, b FROM t",
	`SELECT "Order" FROM t`,
	"SELECT a FROM t ORDER BY a ASC LIMIT 1",
	`SELECT 'x' AS "from";`,
	"SELECT 'it''s', '', NULL, 007",
	"create table Users (ID int primary key, name text not null)",
	"CREATE TABLE t (a TEXT NOT NULL PRIMARY KEY)",
	`CREATE TABLE "my table" ("select" INTEGER, "A""B" TEXT)`,
	"DROP TABLE t",
	"INSERT INTO t (a, b) VALUES (1, 'x'), (?, NULL)",
	"INSERT INTO t VALUES (-1)",
	"UPDATE t SET a = a + 1, b = ? WHERE a > ?",
	"DELETE FROM t WHERE a IS NULL",
	"DELETE FROM t",
	"BEGIN",
	"COMMIT;",
	"ROLLBACK",
	"EXPLAIN SELECT * FROM t WHERE id = ? ORDER BY id DESC",
	"SELECT a -- a comment\nFROM t /* another\none */ WHERE b = '--not a comment'",
	// Words that start SQL emberdb does not support are still fine as names.
	"SELECT distinct FROM t",
	"SELECT distinct - 1, distinct * 2, distinct AS d FROM t",
	"SELECT group, left, right, in, like, between, having, union FROM t WHERE left < right",
	"SELECT a LIKE 'a%' AND b NOT LIKE 'b_' FROM t",
	"SELECT like FROM t WHERE NOT c LIKE 'x%'",
	"SELECT a LIKE '100\\%' ESCAPE '\\' FROM t",
	"SELECT escape FROM t WHERE a NOT LIKE ? ESCAPE escape AND b = 1",
	"CREATE TABLE if (default INTEGER, unique TEXT, check TEXT, index INTEGER, foreign TEXT)",
	"DROP TABLE if",
	"UPDATE t SET in = 1, like = 2 WHERE on = conflict",
	"INSERT INTO join (outer, exists) VALUES (1, 2)",
}

func TestRoundTrip(t *testing.T) {
	for _, in := range validInputs {
		s1 := mustParse(t, in)
		if s2 := mustParse(t, s1); s2 != s1 {
			t.Errorf("%s\n printed  %s\n reparsed %s", in, s1, s2)
		}
	}
}

// A long chain of operators parses without deep recursion, but it builds a
// deep tree, and the printed form puts a parenthesis around every operator.
// The parser limits the height of the tree so that whatever it accepts also
// prints as SQL it accepts.
func TestParseLimitsTreeHeight(t *testing.T) {
	chain := func(n int) string { return "SELECT 1" + strings.Repeat(" + 1", n) }
	s := mustParse(t, chain(1000))
	if again := mustParse(t, s); again != s {
		t.Fatal("a long chain changed when printed and parsed again")
	}
	if got := parseError(chain(1001)); !strings.Contains(got, "expression tree is too deep") {
		t.Fatalf("error = %s", got)
	}
	neg := mustParse(t, "SELECT "+strings.Repeat("- ", 1000)+"1")
	if again := mustParse(t, neg); again != neg {
		t.Fatal("a long chain of minus signs changed when printed and parsed again")
	}
}

// FuzzParse feeds arbitrary text to the parser. It must never panic, and
// whatever it accepts must print as SQL that parses back to the same thing.
func FuzzParse(f *testing.F) {
	for _, in := range validInputs {
		f.Add(in)
	}
	for _, in := range []string{"SELECT", "SELECT (((", "INSERT INTO t VALUES (", "'", `"`, "/*", "--", "SELECT 1 < 2 < 3"} {
		f.Add(in)
	}
	f.Fuzz(func(t *testing.T, src string) {
		stmts, err := ParseAll(src)
		if err != nil {
			return
		}
		printed := make([]string, len(stmts))
		for i, s := range stmts {
			printed[i] = s.String()
		}
		again, err := ParseAll(strings.Join(printed, "; "))
		if err != nil {
			t.Fatalf("printed SQL does not parse: %v\ninput:   %q\nprinted: %q", err, src, printed)
		}
		if len(again) != len(stmts) {
			t.Fatalf("%d statements came back, want %d\ninput: %q", len(again), len(stmts), src)
		}
		for i, s := range again {
			if s.String() != printed[i] {
				t.Fatalf("round trip changed a statement:\nfirst:  %s\nsecond: %s", printed[i], s.String())
			}
		}
	})
}
