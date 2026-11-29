package emberdb

import (
	"testing"

	"github.com/retgere5/emberdb/pkg/sql"
)

func evalSQL(t *testing.T, expr string, en *env) (interface{}, error) {
	t.Helper()
	s, err := sql.Parse("SELECT " + expr)
	if err != nil {
		t.Fatalf("parse %q: %v", expr, err)
	}
	return eval(s.(*sql.Select).Items[0].Expr, en)
}

func checkEval(t *testing.T, cases map[string]interface{}, en *env) {
	t.Helper()
	for expr, want := range cases {
		got, err := evalSQL(t, expr, en)
		if err != nil {
			t.Errorf("%s: %v", expr, err)
		} else if got != want {
			t.Errorf("%s = %#v, want %#v", expr, got, want)
		}
	}
}

func TestEvalValues(t *testing.T) {
	checkEval(t, map[string]interface{}{
		"1 + 2 * 3":   int64(7),
		"(1 + 2) * 3": int64(9),
		"7 / 2":       int64(3),
		"-7 / 2":      int64(-3),
		"7 % 3":       int64(1),
		"-7 % 3":      int64(-1),
		"- - 5":       int64(5),
		"'a' = 'a'":   int64(1),
		"'a' < 'b'":   int64(1),
		"'b' <= 'a'":  int64(0),
		"2 > 3":       int64(0),
		"1 <> 1":      int64(0),
		"3 >= 3":      int64(1),
		"'x'":         "x",
		"NULL":        nil,
	}, &env{})
}

func TestEvalConcat(t *testing.T) {
	checkEval(t, map[string]interface{}{
		"'ember' || 'db'":   "emberdb",
		"'a' || '' || 'b'":  "ab",
		"'a' || 'b' = 'ab'": int64(1),
		"NULL || 'x'":       nil,
		"'x' || NULL":       nil,
	}, &env{})
	for _, expr := range []string{"1 || 'a'", "'a' || 1"} {
		if _, err := evalSQL(t, expr, &env{}); err == nil || err.Error() != "cannot apply || to INTEGER" {
			t.Errorf("%s: expected a TEXT operand error, got %v", expr, err)
		}
	}
}

func TestEvalLike(t *testing.T) {
	checkEval(t, map[string]interface{}{
		"'apple' LIKE 'a%'":          int64(1),
		"'Apple' LIKE 'a%'":          int64(0),
		"'x' NOT LIKE 'a%'":          int64(1),
		"NOT 'apple' LIKE 'a%'":      int64(0),
		"'\u732b' LIKE '_'":          int64(1),
		"'\u732b\u72ac' LIKE '_'":    int64(0),
		"NULL LIKE '%'":              nil,
		"'x' NOT LIKE NULL":          nil,
		"'a' || 'b' LIKE 'a_' AND 1": int64(1),
	}, &env{})
	for expr, want := range map[string]string{
		"1 LIKE 'a'":     "cannot apply LIKE to INTEGER",
		"'a' NOT LIKE 1": "cannot apply NOT LIKE to INTEGER",
	} {
		if _, err := evalSQL(t, expr, &env{}); err == nil || err.Error() != want {
			t.Errorf("%s: got %v, want %q", expr, err, want)
		}
	}
}

func TestEvalNull(t *testing.T) {
	checkEval(t, map[string]interface{}{
		"NULL + 1":         nil,
		"NULL = NULL":      nil,
		"1 < NULL":         nil,
		"-NULL":            nil,
		"NULL AND 0":       int64(0),
		"0 AND NULL":       int64(0),
		"NULL AND 1":       nil,
		"NULL OR 1":        int64(1),
		"NULL OR 0":        nil,
		"0 OR NULL":        nil,
		"NOT NULL":         nil,
		"NOT 0":            int64(1),
		"NOT 7":            int64(0),
		"NULL IS NULL":     int64(1),
		"1 IS NULL":        int64(0),
		"NULL IS NOT NULL": int64(0),
		"0 AND 1 / 0":      int64(0),
		"1 OR 1 / 0":       int64(1),
	}, &env{})
}

func TestEvalErrors(t *testing.T) {
	cases := map[string]string{
		"9223372036854775807 + 1":         "integer overflow",
		"-9223372036854775807 - 2":        "integer overflow",
		"-(-9223372036854775807 - 1)":     "integer overflow",
		"4611686018427387904 * 2":         "integer overflow",
		"(-9223372036854775807 - 1) / -1": "integer overflow",
		"1 / 0":                           "division by zero",
		"1 % 0":                           "division by zero",
		"1 < 'a'":                         "cannot compare INTEGER with TEXT",
		"'a' + 1":                         "cannot apply + to TEXT",
		"-'a'":                            "cannot apply - to TEXT",
		"NOT 'a'":                         "TEXT used as a condition",
		"'a' AND 1":                       "TEXT used as a condition",
		"?":                               "missing value for parameter 1",
		"id":                              "no such column: id",
	}
	for expr, want := range cases {
		if _, err := evalSQL(t, expr, &env{}); err == nil || err.Error() != want {
			t.Errorf("%s: error = %v, want %q", expr, err, want)
		}
	}
}

func TestEvalColumnsAndParams(t *testing.T) {
	en := &env{t: usersTable(), row: []interface{}{int64(3), "ada"}, params: []interface{}{int64(2), int64(5)}}
	checkEval(t, map[string]interface{}{
		"id + 1":           int64(4),
		"name":             "ada",
		"? + ?":            int64(7),
		"id = ? + 1":       int64(1),
		"name IS NULL":     int64(0),
		"id > 2 AND ? < 3": int64(1),
	}, en)
	if _, err := evalSQL(t, "nope", en); err == nil || err.Error() != "no such column: nope" {
		t.Fatalf("unknown column error = %v", err)
	}
}

func TestTruth(t *testing.T) {
	for _, c := range []struct {
		v    interface{}
		want bool
	}{{nil, false}, {int64(0), false}, {int64(-3), true}} {
		if got, err := truth(c.v); err != nil || got != c.want {
			t.Errorf("truth(%v) = %v, %v", c.v, got, err)
		}
	}
	if _, err := truth("x"); err == nil {
		t.Fatal("TEXT was accepted as a condition")
	}
}
