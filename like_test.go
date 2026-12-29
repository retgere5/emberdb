package emberdb

import (
	"strings"
	"testing"
)

func TestMatchLike(t *testing.T) {
	data := []struct {
		value, pattern string
		want           bool
	}{
		{"", "", true}, {"", "%", true}, {"", "_", false},
		{"x", "", false}, {"abc", "a%c", true}, {"abc", "a%d", false},
		{"abcabc", "%b%bc", true}, {"abc", "a__%", true},
		{"\u732b", "_", true}, {"\u732b\u72ac", "_", false},
		{"\xff", "\ufffd", false}, {"Abc", "a%", false}, {"abc", "%c%", true},
		{strings.Repeat("a", 1000), strings.Repeat("%", 24) + "z", false},
	}
	for _, c := range data {
		if got, err := matchLike(c.value, c.pattern, ""); err != nil || got != c.want {
			t.Errorf("matchLike(%q, %q) = %v, %v, want %v", c.value, c.pattern, got, err, c.want)
		}
	}
}
