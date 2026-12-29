package emberdb

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/retgere5/emberdb/internal/crashfs"
	"github.com/retgere5/emberdb/pkg/db"
)

func openSQL(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, path
}

// execer runs statements: a DB or a Conn.
type execer interface {
	Exec(query string, args ...interface{}) (*Result, error)
}

func mustExec(t *testing.T, d execer, q string, args ...interface{}) *Result {
	t.Helper()
	r, err := d.Exec(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return r
}

// render writes rows as "1|ada|NULL, 2|grace|45".
func render(rows [][]interface{}) string {
	var out []string
	for _, row := range rows {
		var cells []string
		for _, v := range row {
			switch v := v.(type) {
			case nil:
				cells = append(cells, "NULL")
			case int64:
				cells = append(cells, strconv.FormatInt(v, 10))
			default:
				cells = append(cells, fmt.Sprint(v))
			}
		}
		out = append(out, strings.Join(cells, "|"))
	}
	return strings.Join(out, ", ")
}

func query(t *testing.T, d execer, q string, args ...interface{}) string {
	t.Helper()
	return render(mustExec(t, d, q, args...).Rows)
}

func execErr(d execer, q string, args ...interface{}) string {
	if _, err := d.Exec(q, args...); err != nil {
		return err.Error()
	}
	return "<no error>"
}

func setupUsers(t *testing.T, d execer) {
	t.Helper()
	mustExec(t, d, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, age INTEGER)")
	mustExec(t, d, "INSERT INTO users VALUES (2, 'grace', 45), (1, 'ada', 36), (3, 'linus', NULL)")
}

func TestCreateInsertSelect(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, age INTEGER)")
	if r := mustExec(t, d, "INSERT INTO users VALUES (2, 'grace', 45), (1, 'ada', 36), (3, 'linus', NULL)"); r.RowsAffected != 3 {
		t.Fatalf("RowsAffected = %d, want 3", r.RowsAffected)
	}
	r := mustExec(t, d, "SELECT * FROM users")
	if got := render(r.Rows); got != "1|ada|36, 2|grace|45, 3|linus|NULL" {
		t.Fatalf("SELECT * = %s", got)
	}
	if fmt.Sprint(r.Columns) != "[id name age]" {
		t.Fatalf("columns = %v", r.Columns)
	}
	r = mustExec(t, d, "SELECT name, age + 1 AS next FROM users WHERE age > ? ORDER BY name DESC LIMIT 2 OFFSET 0", 30)
	if got := render(r.Rows); got != "grace|46, ada|37" || fmt.Sprint(r.Columns) != "[name next]" {
		t.Fatalf("got %s with columns %v", got, r.Columns)
	}
	if got := query(t, d, "SELECT id FROM users WHERE age IS NULL"); got != "3" {
		t.Fatalf("IS NULL = %s", got)
	}
	r = mustExec(t, d, "SELECT id * 2 FROM users WHERE id = 2")
	if got := render(r.Rows); got != "4" || fmt.Sprint(r.Columns) != "[(id * 2)]" {
		t.Fatalf("got %s with columns %v", got, r.Columns)
	}
}

func TestAutoIncrement(t *testing.T) {
	d, path := openSQL(t)
	mustExec(t, d, "CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)")
	mustExec(t, d, "INSERT INTO t (v) VALUES ('a')")
	mustExec(t, d, "INSERT INTO t (v) VALUES ('b')")
	mustExec(t, d, "INSERT INTO t VALUES (10, 'c')")
	mustExec(t, d, "INSERT INTO t (v) VALUES ('d')")
	mustExec(t, d, "INSERT INTO t VALUES (NULL, 'e')")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	mustExec(t, d2, "INSERT INTO t (v) VALUES ('f')")
	if got := query(t, d2, "SELECT * FROM t"); got != "1|a, 2|b, 10|c, 11|d, 12|e, 13|f" {
		t.Fatalf("got %s", got)
	}
}

func TestHiddenRowID(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE log (line TEXT)")
	mustExec(t, d, "INSERT INTO log VALUES ('b'), ('a'), ('b')")
	if got := query(t, d, "SELECT * FROM log"); got != "b, a, b" {
		t.Fatalf("got %s", got)
	}
}

// When the counter for automatic keys reaches the largest integer, an INSERT
// that needs a key from it fails, instead of wrapping around to negative
// keys, and writes nothing.
func TestAutomaticKeysRunOut(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)")
	mustExec(t, d, "INSERT INTO t VALUES (9223372036854775806, 'a')")
	want := "table t has no automatic keys left"
	if got := execErr(d, "INSERT INTO t (v) VALUES ('b')"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// The first row has a key of its own, so it would be written if the
	// check came too late.
	if got := execErr(d, "INSERT INTO t VALUES (5, 'c'), (NULL, 'd')"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	if got := execErr(c, "INSERT INTO t VALUES (6, 'e'), (NULL, 'f')"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	mustExec(t, c, "COMMIT")
	if got := query(t, d, "SELECT * FROM t"); got != "9223372036854775806|a" {
		t.Fatalf("got %s", got)
	}
	mustExec(t, d, "INSERT INTO t VALUES (7, 'g')") // explicit keys still work

	// A table without a primary key numbers its rows the same way. Running
	// that counter out takes too many inserts, so set it directly.
	mustExec(t, d, "CREATE TABLE log (line TEXT)")
	tx, err := d.kv.Begin()
	if err != nil {
		t.Fatal(err)
	}
	tb, err := getTable(tx, "log")
	if err != nil {
		t.Fatal(err)
	}
	tb.nextRowID = math.MaxInt64
	if err := putTable(tx, tb); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := execErr(d, "INSERT INTO log VALUES ('x')"); got != "table log has no automatic keys left" {
		t.Fatalf("got %q", got)
	}
	if got := query(t, d, "SELECT * FROM log"); got != "" {
		t.Fatalf("got %s", got)
	}
}

func TestConstraintErrors(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	mustExec(t, d, "CREATE TABLE tags (name TEXT PRIMARY KEY)")
	mustExec(t, d, "INSERT INTO tags VALUES ('go')")
	cases := []struct {
		q    string
		args []interface{}
		want string
	}{
		{"INSERT INTO users VALUES (1, 'x', 1)", nil, "duplicate primary key: users.id = 1"},
		{"INSERT INTO tags VALUES ('go')", nil, "duplicate primary key: tags.name = 'go'"},
		{"INSERT INTO tags VALUES (NULL)", nil, "NOT NULL constraint failed: tags.name"},
		{"INSERT INTO users (id) VALUES (5)", nil, "NOT NULL constraint failed: users.name"},
		{"INSERT INTO users VALUES (6, 'x', 'old')", nil, "column users.age is INTEGER, got TEXT 'old'"},
		{"INSERT INTO users VALUES (7, 42, 1)", nil, "column users.name is TEXT, got INTEGER 42"},
		{"INSERT INTO users VALUES (1, 'a', 1, 2)", nil, "3 columns but 4 values"},
		{"INSERT INTO nope VALUES (1)", nil, "no such table: nope"},
		{"INSERT INTO users (id, nope) VALUES (1, 2)", nil, "no such column: nope"},
		{"INSERT INTO users (id, id) VALUES (1, 2)", nil, "column id is listed twice"},
		{"INSERT INTO users VALUES (id, 'a', 1)", nil, "VALUES cannot refer to columns"},
		{"CREATE TABLE x (a INT PRIMARY KEY, b INT PRIMARY KEY)", nil, "table x has more than one primary key"},
		{"CREATE TABLE y (a INT, a TEXT)", nil, "duplicate column name: a"},
		{"CREATE TABLE users (a INT)", nil, "table users already exists"},
		{"DROP TABLE nope", nil, "no such table: nope"},
		{"SELECT nope FROM users", nil, "no such column: nope"},
		{"SELECT * FROM users WHERE name", nil, "TEXT used as a condition"},
		{"SELECT * FROM users LIMIT -1", nil, "LIMIT must be a non-negative integer"},
		{"SELECT * FROM users LIMIT 'a'", nil, "LIMIT must be a non-negative integer"},
		{"SELECT id FROM users ORDER BY 2", nil, "ORDER BY position 2 is out of range"},
		{"UPDATE users SET nope = 1", nil, "no such column: nope"},
		{"UPDATE users SET age = 1, age = 2", nil, "column age is assigned twice"},
		{"SELECT ?", []interface{}{1.5}, "unsupported parameter type float64 (use an integer, a string or nil)"},
		{"SELECT ?, ?", []interface{}{1}, "statement needs 2 parameters, got 1"},
		{"SELECT 1", []interface{}{5}, "statement needs 0 parameters, got 1"},
		{"SELEC 1", nil, "line 1, column 1: expected a statement, found selec"},
	}
	for _, c := range cases {
		if got := execErr(d, c.q, c.args...); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
	if got := query(t, d, "SELECT id FROM users"); got != "1, 2, 3" {
		t.Fatalf("failed statements changed the table: %s", got)
	}
}

func TestStatementAtomicity(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	if got := execErr(d, "INSERT INTO users VALUES (8, 'a', 1), (9, 'b', 2), (1, 'dup', 3)"); got != "duplicate primary key: users.id = 1" {
		t.Fatalf("error = %s", got)
	}
	if got := execErr(d, "UPDATE users SET id = 1 WHERE id = 2"); got != "duplicate primary key: users.id = 1" {
		t.Fatalf("error = %s", got)
	}
	if got := execErr(d, "UPDATE users SET id = 5"); got != "duplicate primary key: users.id = 5" {
		t.Fatalf("error = %s", got)
	}
	if got := query(t, d, "SELECT id FROM users"); got != "1, 2, 3" {
		t.Fatalf("after failed statements: %s", got)
	}
	// Keys that move onto keys being moved away do not conflict.
	mustExec(t, d, "UPDATE users SET id = id + 1")
	if got := query(t, d, "SELECT id, name FROM users"); got != "2|ada, 3|grace, 4|linus" {
		t.Fatalf("after shifting the keys: %s", got)
	}

	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "INSERT INTO users VALUES (20, 'x', 1)")
	if got := execErr(c, "INSERT INTO users VALUES (21, 'y', 1), (20, 'dup', 1)"); got != "duplicate primary key: users.id = 20" {
		t.Fatalf("error = %s", got)
	}
	mustExec(t, c, "COMMIT")
	if got := query(t, d, "SELECT id FROM users WHERE id >= 20"); got != "20" {
		t.Fatalf("after the transaction: %s", got)
	}
}

func TestUpdateDelete(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	if r := mustExec(t, d, "UPDATE users SET age = age + 1 WHERE id <= 2"); r.RowsAffected != 2 {
		t.Fatalf("RowsAffected = %d", r.RowsAffected)
	}
	if got := query(t, d, "SELECT id, age FROM users"); got != "1|37, 2|46, 3|NULL" {
		t.Fatalf("after UPDATE: %s", got)
	}
	mustExec(t, d, "UPDATE users SET id = 10, name = name WHERE id = 3")
	if got := query(t, d, "SELECT id, name FROM users"); got != "1|ada, 2|grace, 10|linus" {
		t.Fatalf("after moving a row: %s", got)
	}
	if r := mustExec(t, d, "DELETE FROM users WHERE age > 40"); r.RowsAffected != 1 {
		t.Fatalf("RowsAffected = %d", r.RowsAffected)
	}
	if r := mustExec(t, d, "DELETE FROM users"); r.RowsAffected != 2 {
		t.Fatalf("RowsAffected = %d", r.RowsAffected)
	}
	if got := query(t, d, "SELECT * FROM users"); got != "" {
		t.Fatalf("after DELETE: %s", got)
	}
}

func TestTransactions(t *testing.T) {
	d, _ := openSQL(t)
	setupUsers(t, d)
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "INSERT INTO users VALUES (4, 'x', 1)")
	if got := query(t, c, "SELECT id FROM users WHERE id = 4"); got != "4" {
		t.Fatal("a transaction does not see its own insert")
	}
	if got := query(t, d, "SELECT id FROM users WHERE id = 4"); got != "" {
		t.Fatal("an uncommitted insert is visible outside its transaction")
	}
	mustExec(t, c, "ROLLBACK")
	if got := query(t, c, "SELECT id FROM users WHERE id = 4"); got != "" {
		t.Fatal("ROLLBACK kept the insert")
	}
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "INSERT INTO users VALUES (4, 'x', 1)")
	mustExec(t, c, "COMMIT")
	if got := query(t, d, "SELECT id FROM users WHERE id = 4"); got != "4" {
		t.Fatal("COMMIT lost the insert")
	}
	for _, q := range []struct{ q, want string }{
		{"COMMIT", "no transaction is open"},
		{"ROLLBACK", "no transaction is open"},
	} {
		if got := execErr(c, q.q); got != q.want {
			t.Errorf("%s: %s", q.q, got)
		}
	}
	mustExec(t, c, "BEGIN")
	if got := execErr(c, "BEGIN"); got != "a transaction is already open" {
		t.Errorf("BEGIN twice: %s", got)
	}
	mustExec(t, c, "CREATE TABLE z (a INT)")
	mustExec(t, c, "ROLLBACK")
	if got := execErr(c, "SELECT * FROM z"); got != "no such table: z" {
		t.Fatalf("after rolling back CREATE TABLE: %s", got)
	}
}

func TestConditionalDDL(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE IF NOT EXISTS t (a INTEGER)")
	mustExec(t, d, "INSERT INTO t VALUES (42)")
	mustExec(t, d, "CREATE TABLE IF NOT EXISTS t (different TEXT)")
	mustExec(t, d, "DROP TABLE IF EXISTS absent")
	if got := query(t, d, "SELECT a FROM t"); got != "42" {
		t.Fatalf("original rows after repeated create: %s", got)
	}

	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	mustExec(t, c, "CREATE TABLE IF NOT EXISTS t (different TEXT)")
	mustExec(t, c, "CREATE TABLE IF NOT EXISTS ephemeral (a INTEGER)")
	mustExec(t, c, "DROP TABLE IF EXISTS absent")
	mustExec(t, c, "DROP TABLE IF EXISTS t")
	if got := execErr(c, "SELECT * FROM t"); got != "no such table: t" {
		t.Fatalf("dropped table visible during transaction: %s", got)
	}
	mustExec(t, c, "ROLLBACK")
	if got := query(t, d, "SELECT a FROM t"); got != "42" {
		t.Fatalf("original rows after rollback: %s", got)
	}
	if got := execErr(d, "SELECT * FROM ephemeral"); got != "no such table: ephemeral" {
		t.Fatalf("new table survived rollback: %s", got)
	}
	mustExec(t, d, "CREATE TABLE if (a INTEGER)")
	mustExec(t, d, "DROP TABLE if")
}

func TestRowTooLarge(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE big (id INTEGER PRIMARY KEY, body TEXT)")
	huge := strings.Repeat("x", 5000)
	if got := execErr(d, "INSERT INTO big VALUES (1, ?)", huge); !strings.Contains(got, "row too large") {
		t.Fatalf("error = %s", got)
	}
	c := d.Conn()
	defer c.Close()
	mustExec(t, c, "BEGIN")
	if got := execErr(c, "INSERT INTO big VALUES (2, 'ok'), (3, ?)", huge); !strings.Contains(got, "row too large") {
		t.Fatalf("error = %s", got)
	}
	mustExec(t, c, "COMMIT")
	if got := query(t, d, "SELECT id FROM big"); got != "" {
		t.Fatalf("rows after failed inserts: %s", got)
	}
	mustExec(t, d, "INSERT INTO big VALUES (4, 'small')")
	if got := execErr(d, "UPDATE big SET body = ?", huge); !strings.Contains(got, "row too large") {
		t.Fatalf("error = %s", got)
	}
	if got := query(t, d, "SELECT body FROM big"); got != "small" {
		t.Fatalf("after a failed update: %s", got)
	}
}

func TestConcatRowTooLarge(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE big (id INTEGER PRIMARY KEY, body TEXT)")
	chunk := strings.Repeat("x", 900)
	mustExec(t, d, "INSERT INTO big VALUES (1, ?)", chunk)
	if got := execErr(d, "INSERT INTO big VALUES (2, ? || ?)", chunk, chunk); !strings.Contains(got, "row too large") {
		t.Fatalf("error = %s, want row too large", got)
	}
	if got := query(t, d, "SELECT id FROM big"); got != "1" {
		t.Fatalf("rows after failed insert: %s", got)
	}
}

func TestReopen(t *testing.T) {
	d, path := openSQL(t)
	setupUsers(t, d)
	mustExec(t, d, "CREATE TABLE notes (body TEXT)")
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := query(t, d, "SELECT * FROM users"); got != "1|ada|36, 2|grace|45, 3|linus|NULL" {
		t.Fatalf("after reopening: %s", got)
	}
	tables, err := d.Tables()
	if err != nil || fmt.Sprint(tables) != "[notes users]" {
		t.Fatalf("Tables = %v, %v", tables, err)
	}
	schema, err := d.Schema("users")
	if want := "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL, age INTEGER)"; err != nil || schema != want {
		t.Fatalf("Schema = %q, %v", schema, err)
	}
	mustExec(t, d, "DROP TABLE users")
	if tables, _ := d.Tables(); fmt.Sprint(tables) != "[notes]" {
		t.Fatalf("Tables after DROP = %v", tables)
	}
	mustExec(t, d, "CREATE TABLE users (id INTEGER PRIMARY KEY)")
	if got := query(t, d, "SELECT * FROM users"); got != "" {
		t.Fatalf("a new table with an old name has rows: %s", got)
	}
}

func TestSelectWithoutFrom(t *testing.T) {
	d, _ := openSQL(t)
	r := mustExec(t, d, "SELECT 1 + 2 AS three, 'x', NULL")
	if got := render(r.Rows); got != "3|x|NULL" || fmt.Sprint(r.Columns) != "[three 'x' NULL]" {
		t.Fatalf("got %s with columns %v", got, r.Columns)
	}
	if got := query(t, d, "SELECT 1 WHERE 0"); got != "" {
		t.Fatalf("SELECT 1 WHERE 0 = %s", got)
	}
}

func TestOrderBy(t *testing.T) {
	d, _ := openSQL(t)
	mustExec(t, d, "CREATE TABLE nums (id INTEGER PRIMARY KEY, v INTEGER)")
	mustExec(t, d, "INSERT INTO nums VALUES (1, 30), (2, NULL), (3, 10), (4, 20)")
	for _, c := range []struct{ q, want string }{
		{"SELECT id FROM nums ORDER BY v", "2, 3, 4, 1"},
		{"SELECT id FROM nums ORDER BY v DESC", "1, 4, 3, 2"},
		{"SELECT id, v AS x FROM nums ORDER BY x", "2|NULL, 3|10, 4|20, 1|30"},
		{"SELECT id, v FROM nums ORDER BY 2 DESC", "1|30, 4|20, 3|10, 2|NULL"},
		{"SELECT id FROM nums ORDER BY v + id", "2, 3, 4, 1"},
		{"SELECT id FROM nums ORDER BY id DESC LIMIT 2", "4, 3"},
		{"SELECT id FROM nums LIMIT 2 OFFSET 1", "2, 3"},
		{"SELECT id FROM nums LIMIT 0", ""},
		{"SELECT id FROM nums LIMIT 9223372036854775807 OFFSET 1", "2, 3, 4"},
	} {
		if got := query(t, d, c.q); got != c.want {
			t.Errorf("%s\n got  %s\n want %s", c.q, got, c.want)
		}
	}
}

func TestLikeEscapeParameters(t *testing.T) {
	d, _ := openSQL(t)
	if got := query(t, d, "SELECT ? LIKE ? ESCAPE ?", "100%", "100!%", "!"); got != "1" {
		t.Fatalf("got %q, want 1", got)
	}
}

func TestParameterCountMessage(t *testing.T) {
	d, _ := openSQL(t)
	if got := execErr(d, "SELECT ?"); got != "statement needs 1 parameter, got 0" {
		t.Fatalf("got %s", got)
	}
}

// TestOpenWith opens a SQL database in memory with small pages. The options
// must arrive in package db: the files are in the given file system and not on
// disk, and the page size is the one asked for.
func TestOpenWith(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	fs := crashfs.New()
	d, err := OpenWith(path, &db.Options{FS: fs, PageSize: 1024})
	if err != nil {
		t.Fatal(err)
	}
	setupUsers(t, d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if b, ok := fs.ReadFile(path); !ok || len(b) == 0 {
		t.Error("the database is not in the file system it was opened with")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the database is on disk too: Stat gives error %v", err)
	}

	if d, err := OpenWith(path, &db.Options{FS: fs, PageSize: 2048}); err == nil {
		d.Close()
		t.Error("a database with pages of 1024 bytes opened with 2048")
	}
	d, err = OpenWith(path, &db.Options{FS: fs, PageSize: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := query(t, d, "SELECT name FROM users WHERE id = 2"); got != "grace" {
		t.Errorf("after reopening, user 2 is %q", got)
	}
}

// TestOpenWithNil checks that no options means the defaults, as in Open.
func TestOpenWithNil(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := OpenWith(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	setupUsers(t, d)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := query(t, d, "SELECT count(*) FROM users"); got != "3" {
		t.Errorf("Open finds %s users in the database OpenWith made, want 3", got)
	}
}

func TestOpenTwiceIsLocked(t *testing.T) {
	switch runtime.GOOS {
	case "darwin", "dragonfly", "freebsd", "linux", "netbsd", "openbsd", "windows":
	default:
		t.Skipf("Open takes no lock on %s", runtime.GOOS)
	}
	path := filepath.Join(t.TempDir(), "test.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d2, err := Open(path); !errors.Is(err, ErrLocked) {
		if err == nil {
			d2.Close()
		}
		t.Fatalf("second Open = %v, want ErrLocked", err)
	}
}
