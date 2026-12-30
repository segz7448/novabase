package core

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Auto-number counters live in one row per (collection, field) of the main
// database, so they commit and roll back together with the records that use them.
const sequencesTable = "_nbSequences"

// maxAutoNumber is the largest integer a float64 number field holds exactly.
const maxAutoNumber = 1<<53 - 1

const autoNumberAssignedPrefix = internalCustomFieldKeyPrefix + "_auto_number_"

var errAutoNumberExhausted = errors.New("auto-number sequence is exhausted")

func collectionAutoNumbers(c *Collection) []*NumberField {
	if c == nil || c.IsView() {
		return nil
	}
	var out []*NumberField
	for _, f := range c.Fields {
		if n, ok := f.(*NumberField); ok && n.AutoNumber {
			out = append(out, n)
		}
	}
	return out
}

// floor is the first number the field may hand out (Min when set, else 1).
func (f *NumberField) autoNumberFloor() int64 {
	if f.Min != nil && *f.Min > 1 && *f.Min <= maxAutoNumber {
		return int64(math.Ceil(*f.Min))
	}
	return 1
}

func isMissingSequences(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: "+sequencesTable)
}

func createSequencesTable(app App) error {
	_, err := app.NonconcurrentDB().NewQuery("CREATE TABLE IF NOT EXISTS {{" + sequencesTable + "}} (" +
		"[[collectionId]] TEXT NOT NULL, [[fieldId]] TEXT NOT NULL, [[last]] INTEGER NOT NULL, " +
		"PRIMARY KEY ([[collectionId]], [[fieldId]])) WITHOUT ROWID").Execute()
	return err
}

// nextAutoNumber reserves the next number. It must run inside the transaction
// that inserts the record.
func nextAutoNumber(app App, c *Collection, f *NumberField) (int64, error) {
	params := map[string]any{"c": c.Id, "f": f.Id, "floor": f.autoNumberFloor()}
	advance := func() (int64, error) {
		var n int64
		err := app.NonconcurrentDB().NewQuery("UPDATE {{" + sequencesTable + "}} SET [[last]] = MAX([[last]] + 1, {:floor}) " +
			"WHERE [[collectionId]] = {:c} AND [[fieldId]] = {:f} RETURNING [[last]]").Bind(params).Row(&n)
		return n, err
	}

	n, err := advance()
	if isMissingSequences(err) {
		if err = createSequencesTable(app); err != nil {
			return 0, err
		}
		n, err = advance()
	}
	if errors.Is(err, sql.ErrNoRows) {
		// first use: continue after whatever the column already holds
		q := app.NonconcurrentDB().QuoteSimpleColumnName(f.Name)
		t := app.NonconcurrentDB().QuoteSimpleTableName(c.Name)
		err = app.NonconcurrentDB().NewQuery("INSERT INTO {{" + sequencesTable + "}} ([[collectionId]], [[fieldId]], [[last]]) " +
			"VALUES ({:c}, {:f}, MAX({:floor}, (SELECT CAST(COALESCE(MAX(" + q + "), 0) AS INTEGER) + 1 FROM " + t + "))) RETURNING [[last]]").
			Bind(params).Row(&n)
	}
	if err != nil {
		return 0, fmt.Errorf("failed to reserve auto-number for %s.%s: %w", c.Name, f.Name, err)
	}
	if n > maxAutoNumber || (f.Max != nil && float64(n) > *f.Max) {
		return 0, errAutoNumberExhausted
	}
	return n, nil
}

// bumpAutoNumber keeps the counter ahead of a number set explicitly from Go.
func bumpAutoNumber(app App, c *Collection, f *NumberField, value float64) error {
	if value <= 0 || value > maxAutoNumber {
		return nil
	}
	if err := createSequencesTable(app); err != nil {
		return err
	}
	q := app.NonconcurrentDB().QuoteSimpleColumnName(f.Name)
	t := app.NonconcurrentDB().QuoteSimpleTableName(c.Name)
	_, err := app.NonconcurrentDB().NewQuery("INSERT INTO {{" + sequencesTable + "}} ([[collectionId]], [[fieldId]], [[last]]) " +
		"VALUES ({:c}, {:f}, MAX({:v}, (SELECT CAST(COALESCE(MAX(" + q + "), 0) AS INTEGER) FROM " + t + "))) " +
		"ON CONFLICT ([[collectionId]], [[fieldId]]) DO UPDATE SET [[last]] = MAX([[last]], {:v})").
		Bind(map[string]any{"c": c.Id, "f": f.Id, "v": int64(math.Ceil(value))}).Execute()
	return err
}

// reconcileAutoNumbers moves existing counters past values written while a
// field was not auto-numbered.
func reconcileAutoNumbers(app App, c *Collection) error {
	for _, f := range collectionAutoNumbers(c) {
		q := app.NonconcurrentDB().QuoteSimpleColumnName(f.Name)
		t := app.NonconcurrentDB().QuoteSimpleTableName(c.Name)
		_, err := app.NonconcurrentDB().NewQuery("UPDATE {{" + sequencesTable + "}} SET [[last]] = MAX([[last]], " +
			"(SELECT CAST(COALESCE(MAX(" + q + "), 0) AS INTEGER) FROM " + t + ")) WHERE [[collectionId]] = {:c} AND [[fieldId]] = {:f}").
			Bind(map[string]any{"c": c.Id, "f": f.Id}).Execute()
		if err != nil && !isMissingSequences(err) {
			return err
		}
	}
	return nil
}

func deleteAutoNumbers(app App, collectionId string) error {
	_, err := app.NonconcurrentDB().NewQuery("DELETE FROM {{" + sequencesTable + "}} WHERE [[collectionId]] = {:c}").
		Bind(map[string]any{"c": collectionId}).Execute()
	if isMissingSequences(err) {
		return nil
	}
	return err
}
