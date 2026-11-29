package db

import (
	"encoding/binary"
	"path/filepath"
	"testing"
)

func benchKey(i int) []byte {
	var key [8]byte
	binary.BigEndian.PutUint64(key[:], uint64(i))
	return key[:]
}

func BenchmarkDB(b *testing.B) {
	for _, mode := range []struct {
		name string
		opts Options
	}{
		{"Sync", Options{}},
		{"NoSync", Options{NoSync: true}},
	} {
		b.Run(mode.name, func(b *testing.B) {
			for _, op := range []struct {
				name string
				run  func(*testing.B, *DB)
			}{
				{"Put", benchPut},
				{"PutBatch100", benchPutBatch},
				{"Get100K", benchGet},
				{"Scan100K", benchScan},
			} {
				b.Run(op.name, func(b *testing.B) {
					d, err := Open(filepath.Join(b.TempDir(), "bench.db"), &mode.opts)
					if err != nil {
						b.Fatal(err)
					}
					b.Cleanup(func() {
						if err := d.Close(); err != nil {
							b.Error(err)
						}
					})
					op.run(b, d)
				})
			}
		})
	}
}

func benchPut(b *testing.B, d *DB) {
	value := []byte("value")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := d.Put(benchKey(i), value); err != nil {
			b.Fatal(err)
		}
	}
}

func benchPutBatch(b *testing.B, d *DB) {
	value := []byte("value")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := d.Update(func(tx *Tx) error {
			for j := 0; j < 100; j++ {
				if err := tx.Put(benchKey(i*100+j), value); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			b.Fatal(err)
		}
	}
}

const benchReadKeys = 100_000

func seedBenchReads(b *testing.B, d *DB) {
	b.Helper()
	value := []byte("value")
	if err := d.Update(func(tx *Tx) error {
		for i := 0; i < benchReadKeys; i++ {
			if err := tx.Put(benchKey(i), value); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}
}

func benchGet(b *testing.B, d *DB) {
	seedBenchReads(b, d)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok, err := d.Get(benchKey(i % benchReadKeys)); err != nil || !ok {
			b.Fatalf("get: found=%v err=%v", ok, err)
		}
	}
}

func benchScan(b *testing.B, d *DB) {
	seedBenchReads(b, d)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		count := 0
		if err := d.Scan(func(_, _ []byte) bool {
			count++
			return true
		}); err != nil {
			b.Fatal(err)
		}
		if count != benchReadKeys {
			b.Fatalf("scan visited %d records, want %d", count, benchReadKeys)
		}
	}
}
