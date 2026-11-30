package emberdb

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Every key in the database starts with a byte that says what it holds: 'c'
// for the schema of a table, 'i' for an entry of an index, 'r' for a row.
const (
	prefixCatalog = 'c'
	prefixIndex   = 'i'
	prefixRow     = 'r'
)

// tablePrefix starts every row key of a table: 'r' and the table id in
// big-endian order, so that the rows of one table sit together in the tree.
func tablePrefix(id uint32) []byte {
	b := make([]byte, 5)
	b[0] = prefixRow
	binary.BigEndian.PutUint32(b[1:], id)
	return b
}

// rowKey is the key of the row whose primary key is pk, an int64 or a
// string. The encoding keeps the order of the values: comparing two keys as
// bytes gives the same answer as comparing their values.
func rowKey(id uint32, pk interface{}) []byte {
	k := tablePrefix(id)
	switch v := pk.(type) {
	case int64:
		// Flipping the sign bit moves negative numbers below positive ones,
		// and big-endian puts the most significant byte first.
		return binary.BigEndian.AppendUint64(k, uint64(v)^(1<<63))
	case string:
		// A text key is the last part of the key, so its bytes can go in as
		// they are.
		return append(k, v...)
	}
	panic(fmt.Sprintf("emberdb: primary key of type %T", pk))
}

// indexPrefix starts every entry of an index: 'i' and the index id.
func indexPrefix(id uint32) []byte {
	b := make([]byte, 5)
	b[0] = prefixIndex
	binary.BigEndian.PutUint32(b[1:], id)
	return b
}

// indexKey is the key of the entry that the row with the given key has in
// an index, where v is the row's value of the indexed column: the index
// prefix, the value, and the rest of the row key after its table prefix.
func indexKey(ix *index, v interface{}, rowKey []byte) []byte {
	return append(appendIndexValue(indexPrefix(ix.id), v), rowKey[5:]...)
}

// appendIndexValue appends v in a form that sorts as the values do, NULL
// first, then integers, then text, and that ends where it ends, so that the
// row key can follow it. Text has its zero bytes escaped as 00 FF and is
// closed by 00 01, which sorts below every byte that can come next.
func appendIndexValue(b []byte, v interface{}) []byte {
	switch v := v.(type) {
	case nil:
		return append(b, tagNull)
	case int64:
		b = append(b, tagInt)
		return binary.BigEndian.AppendUint64(b, uint64(v)^(1<<63))
	case string:
		b = append(b, tagText)
		for i := 0; i < len(v); i++ {
			if v[i] == 0 {
				b = append(b, 0, 0xff)
			} else {
				b = append(b, v[i])
			}
		}
		return append(b, 0, 1)
	}
	panic(fmt.Sprintf("emberdb: index value of type %T", v))
}

// readIndexValue reads a value written by appendIndexValue and returns it
// with the number of bytes it took. Damaged input gives an error.
func readIndexValue(b []byte) (interface{}, int, error) {
	if len(b) == 0 {
		return nil, 0, errBadIndex
	}
	switch b[0] {
	case tagNull:
		return nil, 1, nil
	case tagInt:
		if len(b) < 9 {
			return nil, 0, errBadIndex
		}
		return int64(binary.BigEndian.Uint64(b[1:9]) ^ (1 << 63)), 9, nil
	case tagText:
		var s []byte
		for i := 1; i < len(b); i++ {
			if b[i] != 0 {
				s = append(s, b[i])
				continue
			}
			if i+1 == len(b) {
				break
			}
			switch b[i+1] {
			case 0xff:
				s = append(s, 0)
				i++
			case 1:
				return string(s), i + 2, nil
			default:
				return nil, 0, errBadIndex
			}
		}
	}
	return nil, 0, errBadIndex
}

// Tags of the values in an encoded row.
const (
	tagNull = 0
	tagInt  = 1
	tagText = 2
)

var errBadRow = errors.New("emberdb: damaged row")

// encodeRow encodes the values of a row: their number, then for each value a
// tag byte followed by a varint for an integer, or a length and the bytes for
// text.
func encodeRow(vals []interface{}) []byte {
	b := binary.AppendUvarint(nil, uint64(len(vals)))
	for _, v := range vals {
		switch v := v.(type) {
		case nil:
			b = append(b, tagNull)
		case int64:
			b = append(b, tagInt)
			b = binary.AppendVarint(b, v)
		case string:
			b = append(b, tagText)
			b = binary.AppendUvarint(b, uint64(len(v)))
			b = append(b, v...)
		default:
			panic(fmt.Sprintf("emberdb: value of type %T", v))
		}
	}
	return b
}

// decodeRow reverses encodeRow. Damaged input gives an error, never a panic.
func decodeRow(b []byte) ([]interface{}, error) {
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) { // every value takes at least a byte
		return nil, errBadRow
	}
	b = b[k:]
	vals := make([]interface{}, 0, n)
	for i := uint64(0); i < n; i++ {
		if len(b) == 0 {
			return nil, errBadRow
		}
		tag := b[0]
		b = b[1:]
		switch tag {
		case tagNull:
			vals = append(vals, nil)
		case tagInt:
			v, k := binary.Varint(b)
			if k <= 0 {
				return nil, errBadRow
			}
			vals = append(vals, v)
			b = b[k:]
		case tagText:
			l, k := binary.Uvarint(b)
			if k <= 0 || l > uint64(len(b)-k) {
				return nil, errBadRow
			}
			b = b[k:]
			vals = append(vals, string(b[:l]))
			b = b[l:]
		default:
			return nil, errBadRow
		}
	}
	if len(b) != 0 {
		return nil, errBadRow
	}
	return vals, nil
}
