package emberdb

import "unicode/utf8"

// matchLike only retries at the most recent %. It never recurses or tries
// combinations of different wildcard splits.
func matchLike(value, pattern string) bool {
	var v, p int
	afterPercent, consumed := -1, 0
	for v < len(value) {
		if p < len(pattern) {
			ch, n := utf8.DecodeRuneInString(pattern[p:])
			if ch == '%' {
				p += n
				afterPercent, consumed = p, v
				continue
			}
			_, size := utf8.DecodeRuneInString(value[v:])
			if ch == '_' || pattern[p:p+n] == value[v:v+size] {
				p, v = p+n, v+size
				continue
			}
		}
		if afterPercent < 0 {
			return false
		}
		_, size := utf8.DecodeRuneInString(value[consumed:])
		consumed += size
		v, p = consumed, afterPercent
	}
	for p < len(pattern) && pattern[p] == '%' {
		p++
	}
	return p == len(pattern)
}
