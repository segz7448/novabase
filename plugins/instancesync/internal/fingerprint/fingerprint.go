// Package fingerprint describes a versioned, logical SQLite snapshot checksum
// for Turbo Engine X100. It checks equality of the specified schema and stored
// values, independent of row insertion order, WAL layout and free pages.
package fingerprint

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/pocketbase/dbx"
)

const Version = "turbo-x100.logical-snapshot.v2"

var namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)

type Scope struct {
	Table   string
	Columns []string // chosen storage columns; the id is always included
	Schema  string   // caller's agreed schema descriptor, including type and options
	// Optional row supplement, e.g. digests of selected attachment content.
	Supplement func(id string, columns []string, values []any) ([]byte, error)
}

type Snapshot struct {
	Algorithm string `json:"algorithm"`
	Digest    string `json:"digest"`
	Rows      int64  `json:"rows"`
}

// Read expects a builder already bound to one read or write transaction. Do
// not use a plain pool builder: different queries could see different states.
func Read(ctx context.Context, tx *dbx.Tx, input []Scope) (Snapshot, error) {
	if tx == nil || len(input) == 0 {
		return Snapshot{}, errors.New("fingerprint requires a transaction and a scope")
	}
	tables := append([]Scope(nil), input...)
	sort.Slice(tables, func(i, j int) bool { return tables[i].Table < tables[j].Table })
	h := sha256.New()
	writeBytes(h, 'v', []byte(Version))
	var total int64
	seen := map[string]bool{}
	for _, table := range tables {
		canonical := strings.ToLower(table.Table)
		if !namePattern.MatchString(table.Table) || seen[canonical] || table.Schema == "" {
			return Snapshot{}, errors.New("invalid or duplicate fingerprint table")
		}
		seen[canonical] = true
		cols := append([]string(nil), table.Columns...)
		sort.Strings(cols)
		used := map[string]bool{"id": true}
		quoted := []string{`"id"`}
		writeBytes(h, 't', []byte(table.Table))
		writeBytes(h, 's', []byte(table.Schema))
		for _, c := range cols {
			canonical := strings.ToLower(c)
			if !namePattern.MatchString(c) || used[canonical] {
				return Snapshot{}, errors.New("invalid or duplicate fingerprint field")
			}
			used[canonical] = true
			quoted = append(quoted, `"`+c+`"`)
			writeBytes(h, 'c', []byte(c))
		}
		// Qualify columns with a table alias: SQLite's permissive double-quoted
		// string fallback must not turn a misspelled column into a constant.
		for i := range quoted {
			quoted[i] = "r." + quoted[i]
		}
		if err := scan(ctx, tx, h, table, cols, quoted, &total); err != nil {
			return Snapshot{}, err
		}
		writeBytes(h, 'e', nil)
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Algorithm: Version, Digest: hex.EncodeToString(h.Sum(nil)), Rows: total}, nil
}

func scan(ctx context.Context, tx *dbx.Tx, h hash.Hash, table Scope, names, cols []string, total *int64) error {
	rows, err := tx.NewQuery(`SELECT ` + strings.Join(cols, ",") + ` FROM "` + table.Table + `" AS r ORDER BY r."id" COLLATE BINARY`).WithContext(ctx).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	values := make([]any, len(cols))
	destinations := make([]any, len(cols))
	for i := range values {
		destinations[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(destinations...); err != nil {
			return err
		}
		id, ok := values[0].(string)
		if !ok || id == "" {
			return errors.New("snapshot cursor requires a nonempty text record ID")
		}
		writeBytes(h, 'r', nil)
		for _, value := range values {
			if err := writeValue(h, value); err != nil {
				return err
			}
		}
		if table.Supplement != nil {
			extra, err := table.Supplement(id, names, values[1:])
			if err != nil {
				return err
			}
			writeBytes(h, 'a', extra)
		}
		*total += 1
	}
	return rows.Err()
}

func writeValue(h hash.Hash, v any) error {
	var b [8]byte
	switch x := v.(type) {
	case nil:
		writeBytes(h, 'n', nil)
	case string:
		writeBytes(h, 's', []byte(x))
	case []byte:
		writeBytes(h, 'b', x)
	case int64:
		binary.BigEndian.PutUint64(b[:], uint64(x))
		writeBytes(h, 'i', b[:])
	case float64:
		binary.BigEndian.PutUint64(b[:], math.Float64bits(x))
		writeBytes(h, 'f', b[:])
	case bool:
		if x {
			writeBytes(h, 'y', nil)
		} else {
			writeBytes(h, 'z', nil)
		}
	default:
		return fmt.Errorf("unsupported SQLite storage type %T", v)
	}
	return nil
}

func writeBytes(h hash.Hash, kind byte, raw []byte) {
	var b [9]byte
	b[0] = kind
	binary.BigEndian.PutUint64(b[1:], uint64(len(raw)))
	_, _ = h.Write(b[:])
	_, _ = h.Write(raw)
}
