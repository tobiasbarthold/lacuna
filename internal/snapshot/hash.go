package snapshot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"math"
)

// ContentHash is a logical hash of every shipped row of db (tables in name order, rows
// in primary-key order, values with their SQLite storage class). Two databases with the
// same shipped rows hash equal regardless of page layout, FTS state or local-only tables,
// so a delta-updated database can be checked against the manifest.
func ContentHash(ctx context.Context, db *sql.DB) (string, map[string]int64, error) {
	tables, err := shippedTables(ctx, db, "main")
	if err != nil {
		return "", nil, err
	}
	h := sha256.New()
	counts := map[string]int64{}
	for _, t := range tables {
		n, err := hashTable(ctx, db, t, h)
		if err != nil {
			return "", nil, fmt.Errorf("hash %s: %w", t.Name, err)
		}
		counts[t.Name] = n
	}
	return hex.EncodeToString(h.Sum(nil)), counts, nil
}

func hashTable(ctx context.Context, db *sql.DB, t table, h hash.Hash) (int64, error) {
	writeStr(h, 'T', t.Name)
	for _, c := range t.Cols {
		writeStr(h, 'c', c)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+t.colList("")+` FROM main.`+quoteIdent(t.Name)+` ORDER BY `+t.pkList(""))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	vals := make([]any, len(t.Cols))
	ptrs := make([]any, len(t.Cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var n int64
	var buf [9]byte
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return 0, err
		}
		h.Write([]byte{'R'})
		for _, v := range vals {
			switch x := v.(type) {
			case nil:
				h.Write([]byte{'n'})
			case int64:
				buf[0] = 'i'
				binary.BigEndian.PutUint64(buf[1:], uint64(x))
				h.Write(buf[:])
			case float64:
				buf[0] = 'f'
				binary.BigEndian.PutUint64(buf[1:], math.Float64bits(x))
				h.Write(buf[:])
			case string:
				writeStr(h, 's', x)
			case []byte:
				buf[0] = 'b'
				binary.BigEndian.PutUint64(buf[1:], uint64(len(x)))
				h.Write(buf[:])
				h.Write(x)
			case bool:
				b := int64(0)
				if x {
					b = 1
				}
				buf[0] = 'i'
				binary.BigEndian.PutUint64(buf[1:], uint64(b))
				h.Write(buf[:])
			default:
				writeStr(h, 'x', fmt.Sprint(x))
			}
		}
		n++
	}
	return n, rows.Err()
}

func writeStr(h hash.Hash, tag byte, s string) {
	var buf [9]byte
	buf[0] = tag
	binary.BigEndian.PutUint64(buf[1:], uint64(len(s)))
	h.Write(buf[:])
	h.Write([]byte(s))
}
