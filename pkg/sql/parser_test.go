package sql

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, src string) string {
	t.Helper()
	s, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	return s.String()
}

func parseError(src string) string {
	if _, err := Parse(src); err != nil {
		return err.Error()
	}
	return "<no error>"
}

func TestParsePrecedence(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT 1 + 2 * 3", "SELECT (1 + (2 * 3))"},
		{"SELECT (1 + 2) * 3", "SELECT ((1 + 2) * 3)"},
		{"SELECT 1 - 2 - 3", "SELECT ((1 - 2) - 3)"},
		{"SELECT -a * b", "SELECT ((-a) * b)"},
		{"SELECT a OR b AND c", "SELECT (a OR (b AND c))"},
		{"SELECT NOT a = b", "SELECT (NOT (a = b))"},
		{"SELECT a = 1 AND b <> 2", "SELECT ((a = 1) AND (b != 2))"},
		{"SELECT a IS NOT NULL OR b IS NULL", "SELECT ((a IS NOT NULL) OR (b IS NULL))"},
		{"SELECT 7 % 3 / 2", "SELECT ((7 % 3) / 2)"},
		{"SELECT NOT NOT a", "SELECT (NOT (NOT a))"},
		{"SELECT - - 1", "SELECT (-(-1))"},
		{"SELECT a + 1 IS NULL", "SELECT ((a + 1) IS NULL)"},
		{"SELECT a = b IS NULL", "SELECT ((a = b) IS NULL)"},
		{"SELECT NOT a IS NULL", "SELECT (NOT (a IS NULL))"},
		{"SELECT (1 < 2) < 3", "SELECT ((1 < 2) < 3)"},
	}
	for _, c := range cases {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseSelect(t *testing.T) {
	cases := []struct{ in, want string }{
		{"select * from Users where id >= ? and name = ? order by name desc, id limit ? offset 3",
			"SELECT * FROM users WHERE ((id >= ?) AND (name = ?)) ORDER BY name DESC, id LIMIT ? OFFSET 3"},
		{"SELECT a AS x, b FROM t", "SELECT a AS x, b FROM t"},
		{`SELECT "Order" FROM t`, `SELECT "Order" FROM t`},
		{"SELECT a FROM t ORDER BY a ASC LIMIT 1", "SELECT a FROM t ORDER BY a LIMIT 1"},
		{"SELECT 'x' AS \"from\";", `SELECT 'x' AS "from"`},
	}
	for _, c := range cases {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseNumbersParams(t *testing.T) {
	s, err := Parse("SELECT ? FROM t WHERE a = ? LIMIT ?")
	if err != nil {
		t.Fatal(err)
	}
	sel := s.(*Select)
	got := []int{
		sel.Items[0].Expr.(*Param).Index,
		sel.Where.(*Binary).R.(*Param).Index,
		sel.Limit.(*Param).Index,
	}
	if got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("param indexes = %v, want [1 2 3]", got)
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT", "line 1, column 7: expected an expression, found end of input"},
		{"SELECT a FROM", "line 1, column 14: expected a table name, found end of input"},
		{"SELECT a b FROM t", "line 1, column 10: expected end of statement, found b"},
		{"SELECT 1 < 2 < 3", "line 1, column 14: comparison operators cannot be chained"},
		{"SELECT (1", "line 1, column 10: expected ), found end of input"},
		{"SELECT *, a FROM t", "line 1, column 9: SELECT * cannot be combined with other result columns"},
		{"SELECT a AS 1", "line 1, column 13: expected an alias, found 1"},
		{"SELECT a FROM t ORDER a", "line 1, column 23: expected BY, found a"},
		{"SELECT a IS 1", "line 1, column 13: expected NULL, found 1"},
		{"SELECT 'abc", "line 1, column 8: unterminated string"},
	}
	for _, c := range cases {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseKeywordAsNameHint(t *testing.T) {
	want := `line 1, column 15: expected a table name, found keyword ORDER (write "order" to use it as a name)`
	if got := parseError("SELECT * FROM order"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestParseRejectsDeepNesting(t *testing.T) {
	deep := "SELECT " + strings.Repeat("(", 10000) + "1" + strings.Repeat(")", 10000)
	if got := parseError(deep); !strings.Contains(got, "nested too deeply") {
		t.Fatalf("error = %s", got)
	}
	shallow := "SELECT " + strings.Repeat("(", 100) + "1" + strings.Repeat(")", 100)
	if got := mustParse(t, shallow); got != "SELECT 1" {
		t.Fatalf("got %s", got)
	}
}

func TestParseStatements(t *testing.T) {
	cases := []struct{ in, want string }{
		{"create table Users (ID int primary key, name text not null)",
			"CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)"},
		{"CREATE TABLE t (a TEXT NOT NULL PRIMARY KEY)", "CREATE TABLE t (a TEXT PRIMARY KEY NOT NULL)"},
		{"DROP TABLE t", "DROP TABLE t"},
		{"INSERT INTO t (a, b) VALUES (1, 'x'), (?, NULL)", "INSERT INTO t (a, b) VALUES (1, 'x'), (?, NULL)"},
		{"INSERT INTO t VALUES (-1)", "INSERT INTO t VALUES ((-1))"},
		{"UPDATE t SET a = a + 1, b = ? WHERE a > ?", "UPDATE t SET a = (a + 1), b = ? WHERE (a > ?)"},
		{"DELETE FROM t WHERE a IS NULL", "DELETE FROM t WHERE (a IS NULL)"},
		{"DELETE FROM t", "DELETE FROM t"},
		{"BEGIN", "BEGIN"},
		{"COMMIT;", "COMMIT"},
		{"ROLLBACK", "ROLLBACK"},
	}
	for _, c := range cases {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseStatementErrors(t *testing.T) {
	cases := []struct{ in, want string }{
		{"CREATE TABLE t ()", "line 1, column 17: expected a column name, found )"},
		{"CREATE TABLE t (a FLOAT)", "line 1, column 19: expected INTEGER or TEXT, found float"},
		{"CREATE TABLE t (a INT NOT NULL NOT NULL)", "line 1, column 32: duplicate NOT NULL"},
		{"CREATE TABLE t (a INT PRIMARY KEY PRIMARY KEY)", "line 1, column 35: duplicate PRIMARY KEY"},
		{"INSERT INTO t () VALUES (1)", "line 1, column 16: expected a column name, found )"},
		{"INSERT INTO t VALUES ()", "line 1, column 23: expected an expression, found )"},
		{"INSERT INTO t (a) VALUES (1", "line 1, column 28: expected ), found end of input"},
		{"UPDATE t SET WHERE a = 1",
			`line 1, column 14: expected a column name, found keyword WHERE (write "where" to use it as a name)`},
		{"UPDATE t SET a 1", "line 1, column 16: expected =, found 1"},
		{"DELETE t", "line 1, column 8: expected FROM, found t"},
	}
	for _, c := range cases {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

// SQL that emberdb does not support yet gets an error that says so, pointing
// at where the unsupported part starts.
func TestParseUnsupported(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT count(DISTINCT a) FROM t", "line 1, column 14: DISTINCT inside a function is not supported yet"},
		{"SELECT DISTINCT a FROM t", "line 1, column 8: DISTINCT is not supported yet"},
		{"SELECT DISTINCT * FROM t", "line 1, column 8: DISTINCT is not supported yet"},
		{"SELECT * FROM a JOIN b ON a.id = b.id", "line 1, column 17: joins are not supported yet"},
		{"SELECT * FROM a LEFT OUTER JOIN b", "line 1, column 17: joins are not supported yet"},
		{"SELECT * FROM a, b", "line 1, column 16: joins are not supported yet"},
		{"SELECT * FROM users u", "line 1, column 21: table aliases are not supported yet"},
		{"SELECT * FROM users AS u", "line 1, column 21: table aliases are not supported yet"},
		{"SELECT * FROM users u JOIN orders o ON u.id = o.user_id", "line 1, column 23: joins are not supported yet"},
		{"SELECT a FROM t UNION SELECT b FROM u", "line 1, column 17: UNION is not supported yet"},
		{"SELECT * FROM t WHERE id IN (SELECT id FROM u)", "line 1, column 30: subqueries are not supported yet"},
		{"SELECT * FROM users WHERE id IN (SELECT user_id FROM orders)", "line 1, column 34: subqueries are not supported yet"},
		{"SELECT (SELECT 1)", "line 1, column 9: subqueries are not supported yet"},
		{"SELECT u.name FROM u", "line 1, column 8: qualified names such as u.name are not supported yet"},
		{"SELECT 1.5", "line 1, column 8: decimal numbers are not supported, only integers"},
		{"SELECT .5", "line 1, column 8: decimal numbers are not supported, only integers"},
		{"CREATE VIEW v AS SELECT 1", "line 1, column 8: CREATE VIEW is not supported yet"},
		{"ALTER TABLE t ADD COLUMN b TEXT", "line 1, column 1: ALTER TABLE is not supported yet"},
		{"WITH x AS (SELECT 1) SELECT * FROM x", "line 1, column 1: WITH is not supported yet"},
		{"TRUNCATE TABLE t", "line 1, column 1: TRUNCATE is not supported; use DELETE FROM to empty a table"},
		{"REPLACE INTO t VALUES (1)", "line 1, column 1: REPLACE is not supported yet"},
		{"INSERT OR REPLACE INTO t VALUES (1)", "line 1, column 8: INSERT OR REPLACE is not supported yet"},
		{"INSERT INTO t VALUES (1) ON CONFLICT DO NOTHING", "line 1, column 26: ON CONFLICT is not supported yet"},
		{"DELETE FROM t WHERE a = 1 RETURNING *", "line 1, column 27: RETURNING is not supported yet"},
		{"CREATE TABLE t (id INTEGER PRIMARY KEY AUTOINCREMENT)",
			"line 1, column 40: AUTOINCREMENT is not needed: an INTEGER PRIMARY KEY is numbered automatically"},
		{"CREATE TABLE t (a TEXT DEFAULT 'x')", "line 1, column 24: DEFAULT is not supported yet"},
		{"CREATE TABLE t (a TEXT UNIQUE)", "line 1, column 24: UNIQUE is not supported yet"},
		{"CREATE TABLE t (a INTEGER REFERENCES u)", "line 1, column 27: REFERENCES is not supported yet"},
		{"CREATE TABLE t (a INTEGER, UNIQUE (a))", "line 1, column 28: UNIQUE is not supported yet"},
		{"CREATE TABLE t (a INTEGER, CHECK (a > 0))", "line 1, column 28: CHECK is not supported yet"},
		{"CREATE TABLE t (a INTEGER, FOREIGN KEY (a) REFERENCES u)", "line 1, column 28: FOREIGN KEY is not supported yet"},
		{"CREATE TABLE t (a INTEGER, PRIMARY KEY (a))",
			"line 1, column 28: a separate PRIMARY KEY (...) is not supported yet; write PRIMARY KEY after the column's type"},
		{"SELECT a FROM t ORDER BY a COLLATE nocase", "line 1, column 28: COLLATE is not supported yet"},
		{"EXPLAIN SELECT max(DISTINCT a) FROM t", "line 1, column 20: DISTINCT inside a function is not supported yet"},
	}
	for _, c := range cases {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	// A script stops at the same place.
	for _, c := range []struct{ in, want string }{
		{"SELECT count(DISTINCT a) FROM t; SELECT 1", "line 1, column 14: DISTINCT inside a function is not supported yet"},
	} {
		_, err := ParseAll(c.in)
		if err == nil || err.Error() != c.want {
			t.Errorf("ParseAll(%q) error = %v, want %q", c.in, err, c.want)
		}
	}
}

func TestParseTrailingInput(t *testing.T) {
	cases := []struct{ in, want string }{
		{"SELECT 1; SELECT 2",
			"line 1, column 11: expected end of statement, found keyword SELECT (use ParseAll for several statements)"},
		{"", "line 1, column 1: empty statement"},
		{"  ;", "line 1, column 3: empty statement"},
	}
	for _, c := range cases {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%q\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	mustParse(t, "SELECT 1;")
}

func TestParseAll(t *testing.T) {
	stmts, err := ParseAll("BEGIN; INSERT INTO t VALUES (?);; SELECT ? ; COMMIT")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range stmts {
		got = append(got, s.String())
	}
	if want := "BEGIN|INSERT INTO t VALUES (?)|SELECT ?|COMMIT"; strings.Join(got, "|") != want {
		t.Fatalf("got %q, want %q", strings.Join(got, "|"), want)
	}
	if i := stmts[1].(*Insert).Rows[0][0].(*Param).Index; i != 1 {
		t.Fatalf("param in the INSERT has index %d, want 1", i)
	}
	if i := stmts[2].(*Select).Items[0].Expr.(*Param).Index; i != 1 {
		t.Fatalf("param in the SELECT has index %d, want 1", i)
	}
	for _, src := range []string{"", ";;", " -- just a comment\n"} {
		if stmts, err := ParseAll(src); err != nil || len(stmts) != 0 {
			t.Fatalf("ParseAll(%q) = %d statements, %v", src, len(stmts), err)
		}
	}
	_, err = ParseAll("SELECT 1 SELECT 2")
	if want := "line 1, column 10: expected ; or end of input, found keyword SELECT"; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestParseExplain(t *testing.T) {
	if got := mustParse(t, "explain select * from t where id = ?"); got != "EXPLAIN SELECT * FROM t WHERE (id = ?)" {
		t.Fatalf("got %s", got)
	}
	want := "line 1, column 9: expected a statement to explain, found keyword EXPLAIN"
	if got := parseError("EXPLAIN EXPLAIN SELECT 1"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// LIKE, DISTINCT and the other words that the parser looks for are not
// keywords, so it finds them by the text of a name. A name in double quotes
// is always a name.
func TestQuotedWordsStayNames(t *testing.T) {
	if got, want := mustParse(t, `SELECT "like" FROM t WHERE "like" LIKE 'a%'`), "SELECT like FROM t WHERE (like LIKE 'a%')"; got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	cases := []struct{ in, want string }{
		{`SELECT 'a' "like" 'a'`, "line 1, column 12: expected end of statement, found like"},
		{`SELECT 'a' NOT "like" 'a'`, "line 1, column 12: expected end of statement, found keyword NOT"},
		{`SELECT "distinct" a FROM t`, "line 1, column 19: expected end of statement, found a"},
	}
	for _, c := range cases {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseLikeEscape(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"SELECT a LIKE b || '%' escape ? AND c", "SELECT ((a LIKE (b || '%') ESCAPE ?) AND c)"},
		{"SELECT a NOT LIKE ? ESCAPE e || '' IS NULL", "SELECT ((a NOT LIKE ? ESCAPE (e || '')) IS NULL)"},
		{"SELECT escape LIKE escape ESCAPE escape", "SELECT (escape LIKE escape ESCAPE escape)"},
	} {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	for _, in := range []string{
		"SELECT a LIKE b ESCAPE",
		"SELECT a LIKE b \"escape\" c",
		"SELECT a LIKE b ESCAPE c = d",
		"SELECT a = b ESCAPE c",
	} {
		if parseError(in) == "<no error>" {
			t.Errorf("accepted %s", in)
		}
	}
}

func TestParseInBetween(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"SELECT a IN (1, 2, 3)", "SELECT (a IN (1, 2, 3))"},
		{"SELECT a NOT IN (?)", "SELECT (a NOT IN (?))"},
		{"SELECT a IN (1) AND b", "SELECT ((a IN (1)) AND b)"},
		{"SELECT a IN (b = 1, NOT c)", "SELECT (a IN ((b = 1), (NOT c)))"},
		{"SELECT a BETWEEN 1 AND 2 AND b = 3", "SELECT ((a BETWEEN 1 AND 2) AND (b = 3))"},
		{"SELECT a NOT BETWEEN 1 + 1 AND 2 * 3", "SELECT (a NOT BETWEEN (1 + 1) AND (2 * 3))"},
		{"SELECT NOT a BETWEEN 1 AND 2", "SELECT (NOT (a BETWEEN 1 AND 2))"},
		{"SELECT a IN (1, 2) IS NULL", "SELECT ((a IN (1, 2)) IS NULL)"},
		{"SELECT a || 'x' IN ('ax', b)", "SELECT ((a || 'x') IN ('ax', b))"},
		{"SELECT in FROM t WHERE in IN (in)", "SELECT in FROM t WHERE (in IN (in))"},
		{"SELECT between FROM t WHERE between BETWEEN between AND 2", "SELECT between FROM t WHERE (between BETWEEN between AND 2)"},
	} {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"SELECT a IN 1", "line 1, column 13: expected (, found 1"},
		{"SELECT a IN ()", "line 1, column 14: expected an expression, found )"},
		{"SELECT a IN (1,)", "line 1, column 16: expected an expression, found )"},
		{"SELECT a NOT IN 1", "line 1, column 17: expected (, found 1"},
		{"SELECT a BETWEEN 1", "line 1, column 19: expected AND, found end of input"},
		{"SELECT a BETWEEN 1 OR 2", "line 1, column 20: expected AND, found keyword OR"},
		{"SELECT a = 1 IN (1)", "line 1, column 14: comparison operators cannot be chained"},
		{"SELECT a IN (1) = 1", "line 1, column 17: comparison operators cannot be chained"},
		{"SELECT a BETWEEN 1 AND 2 BETWEEN 3 AND 4", "line 1, column 26: comparison operators cannot be chained"},
		{"SELECT a LIKE 'x' NOT IN (1)", "line 1, column 19: comparison operators cannot be chained"},
		{"SELECT a \"in\" (1)", "line 1, column 10: expected end of statement, found in"},
	} {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseFunctionsAndGroups(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"SELECT count(*) FROM t", "SELECT count(*) FROM t"},
		{"SELECT COUNT(*), Max(a + 1) FROM t", "SELECT count(*), max((a + 1)) FROM t"},
		{"SELECT coalesce(a, b, 0), lower(name)", "SELECT coalesce(a, b, 0), lower(name)"},
		{"SELECT a, sum(b) FROM t WHERE c GROUP BY a HAVING sum(b) > 1 ORDER BY 2 DESC LIMIT 3",
			"SELECT a, sum(b) FROM t WHERE c GROUP BY a HAVING (sum(b) > 1) ORDER BY 2 DESC LIMIT 3"},
		{"SELECT a FROM t GROUP BY a, b + 1", "SELECT a FROM t GROUP BY a, (b + 1)"},
		{"SELECT 1 HAVING 1", "SELECT 1 HAVING 1"},
		{"SELECT count FROM t", "SELECT count FROM t"},
		{"SELECT group, having FROM t GROUP BY group HAVING having", "SELECT group, having FROM t GROUP BY group HAVING having"},
		{"SELECT count(distinct) FROM t", "SELECT count(distinct) FROM t"},
	} {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"SELECT count()", "line 1, column 14: expected an expression, found )"},
		{"SELECT count(a", "line 1, column 15: expected ), found end of input"},
		{"SELECT a FROM t GROUP BY", "line 1, column 25: expected an expression, found end of input"},
		{"SELECT a FROM t HAVING", "line 1, column 23: expected an expression, found end of input"},
	} {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestParseIndexes(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"CREATE INDEX i ON t (a)", "CREATE INDEX i ON t (a)"},
		{"create unique index if not exists i on t (a)", "CREATE UNIQUE INDEX IF NOT EXISTS i ON t (a)"},
		{"DROP INDEX i", "DROP INDEX i"},
		{"DROP INDEX IF EXISTS i", "DROP INDEX IF EXISTS i"},
		{"CREATE INDEX index ON on (unique)", "CREATE INDEX index ON on (unique)"},
		{"CREATE INDEX if ON t (a)", "CREATE INDEX if ON t (a)"},
	} {
		if got := mustParse(t, c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"CREATE INDEX i ON t (a, b)", "line 1, column 23: an index on more than one column is not supported yet"},
		{"CREATE INDEX i t (a)", "line 1, column 16: expected ON, found t"},
		{"CREATE UNIQUE i ON t (a)", "line 1, column 15: expected INDEX, found i"},
		{"DROP INDEX", "line 1, column 11: expected an index name, found end of input"},
		{"CREATE INDEX i ON t ()", "line 1, column 22: expected a column name, found )"},
		{"CREATE INDEX i ON t (a", "line 1, column 23: expected ), found end of input"},
	} {
		if got := parseError(c.in); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}
