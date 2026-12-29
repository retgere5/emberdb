package emberdb

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// matchLike only retries at the most recent %. It never recurses or tries
// combinations of different wildcard splits.
func matchLike(value, pattern, escape string) (bool, error) {
	// Check even if the match fails early. Pairs of trailing escapes
	// stand for literal characters, leaving an error only for odd runs.
	if escape != "" {
		odd := false
		for tail := pattern; strings.HasSuffix(tail, escape); tail = strings.TrimSuffix(tail, escape) {
			odd = !odd
		}
		if odd {
			return false, errors.New("LIKE pattern ends with an escape character")
		}
	}
	var v, p int
	afterPercent, consumed := -1, 0
	for v < len(value) {
		if p < len(pattern) {
			escaped := escape != "" && strings.HasPrefix(pattern[p:], escape)
			if escaped {
				p += len(escape)
			}
			ch, n := utf8.DecodeRuneInString(pattern[p:])
			if !escaped && ch == '%' {
				p += n
				afterPercent, consumed = p, v
				continue
			}
			_, size := utf8.DecodeRuneInString(value[v:])
			if (!escaped && ch == '_') || pattern[p:p+n] == value[v:v+size] {
				p, v = p+n, v+size
				continue
			}
		}
		if afterPercent < 0 {
			return false, nil
		}
		_, size := utf8.DecodeRuneInString(value[consumed:])
		consumed += size
		v, p = consumed, afterPercent
	}
	for escape != "%" && p < len(pattern) && pattern[p] == '%' {
		p++
	}
	return p == len(pattern), nil
}
