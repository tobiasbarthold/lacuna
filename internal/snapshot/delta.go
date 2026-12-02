package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/tobiasbarthold/lacuna/internal/store"
)

// A delta is a small SQLite file: for every shipped table T, "up_T" holds the rows of the
// new snapshot that are new or changed and "del_T" the primary keys of rows that are gone;
// delta_meta records versions, content hashes, the schema and the table list.

// errNoDelta means the two snapshots cannot be diffed (different schema or tables).
var errNoDelta = errors.New("snapshot: schemas differ, no delta possible")

// deltaStats counts the rows a delta carries.
type deltaStats struct {
	Upserts, Deletes int64
}

// makeDelta writes the delta from prevPath to newPath into outPath (uncompressed SQLite).
func makeDelta(ctx context.Context, prevPath, newPath, outPath string, from, to, fromHash, toHash string) (deltaStats, error) {
	var st deltaStats
	os.Remove(outPath)
	db, err := openRaw(newPath, true)
	if err != nil {
		return st, err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS prev`, store.FileURI(prevPath, "mode=ro")); err != nil {
		return st, fmt.Errorf("attach prev: %w", err)
	}
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS d`, store.FileURI(outPath, "")); err != nil {
		return st, fmt.Errorf("attach delta: %w", err)
	}
	newT, err := shippedTables(ctx, db, "main")
	if err != nil {
		return st, err
	}
	prevT, err := shippedTables(ctx, db, "prev")
	if err != nil {
		return st, err
	}
	var newSchema, prevSchema int
	if err := db.QueryRowContext(ctx, `PRAGMA main.user_version`).Scan(&newSchema); err != nil {
		return st, err
	}
	if err := db.QueryRowContext(ctx, `PRAGMA prev.user_version`).Scan(&prevSchema); err != nil {
		return st, err
	}
	if newSchema != prevSchema || !sameTables(newT, prevT) {
		return st, errNoDelta
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return st, err
	}
	defer tx.Rollback()
	names := make([]string, len(newT))
	for i, t := range newT {
		names[i] = t.Name
		up, del := quoteIdent("up_"+t.Name), quoteIdent("del_"+t.Name)
		stmts := []string{
			`CREATE TABLE d.` + up + ` (` + t.colDefs(t.Cols) + `)`,
			`INSERT INTO d.` + up + ` SELECT ` + t.colList("") + ` FROM main.` + quoteIdent(t.Name) +
				` EXCEPT SELECT ` + t.colList("") + ` FROM prev.` + quoteIdent(t.Name),
			`CREATE TABLE d.` + del + ` (` + t.colDefs(t.PK) + `)`,
			`INSERT INTO d.` + del + ` SELECT ` + t.pkList("") + ` FROM prev.` + quoteIdent(t.Name) +
				` EXCEPT SELECT ` + t.pkList("") + ` FROM main.` + quoteIdent(t.Name),
		}
		for _, s := range stmts {
			if _, err := tx.ExecContext(ctx, s); err != nil {
				return st, fmt.Errorf("delta %s: %w", t.Name, err)
			}
		}
		var n int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM d.`+up).Scan(&n); err != nil {
			return st, err
		}
		st.Upserts += n
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM d.`+del).Scan(&n); err != nil {
			return st, err
		}
		st.Deletes += n
	}
	tablesJSON, _ := json.Marshal(names)
	if _, err := tx.ExecContext(ctx, `CREATE TABLE d.delta_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return st, err
	}
	for k, v := range map[string]string{
		"format": strconv.Itoa(FormatVersion), "from": from, "to": to, "from_hash": fromHash, "to_hash": toHash,
		"schema": strconv.Itoa(newSchema), "tables": string(tablesJSON),
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO d.delta_meta(key, value) VALUES(?, ?)`, k, v); err != nil {
			return st, err
		}
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	if _, err := db.ExecContext(ctx, `DETACH DATABASE d`); err != nil {
		return st, err
	}
	return st, nil
}

// applyDelta applies the (uncompressed) delta at deltaPath to the database at dbPath in
// one transaction. The target must be at the delta's base version and schema; callers
// verify the content hash afterwards.
func applyDelta(ctx context.Context, dbPath, deltaPath string) error {
	db, err := openRaw(dbPath, false)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS d`, store.FileURI(deltaPath, "mode=ro")); err != nil {
		return fmt.Errorf("attach delta: %w", err)
	}
	meta := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM d.delta_meta`)
	if err != nil {
		return fmt.Errorf("delta meta: %w", err)
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return err
		}
		meta[k] = v
	}
	rows.Close()
	if f, _ := strconv.Atoi(meta["format"]); f == 0 || f > FormatVersion {
		return fmt.Errorf("delta format %q not supported", meta["format"])
	}
	schema, err := userVersion(ctx, db)
	if err != nil {
		return err
	}
	if strconv.Itoa(schema) != meta["schema"] {
		return fmt.Errorf("delta is for schema %s, database has %d", meta["schema"], schema)
	}
	tables, err := shippedTables(ctx, db, "main")
	if err != nil {
		return err
	}
	var names []string
	if err := json.Unmarshal([]byte(meta["tables"]), &names); err != nil {
		return fmt.Errorf("delta tables: %w", err)
	}
	if len(names) != len(tables) {
		return fmt.Errorf("delta covers %d tables, database has %d", len(names), len(tables))
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, t := range tables {
		if names[i] != t.Name {
			return fmt.Errorf("delta table %q, database table %q", names[i], t.Name)
		}
		up, del := `d.`+quoteIdent("up_"+t.Name), `d.`+quoteIdent("del_"+t.Name)
		key := t.pkList("")
		if len(t.PK) > 1 {
			key = "(" + key + ")"
		}
		// Changed rows are deleted and re-inserted so the FTS triggers see both events.
		stmts := []string{
			`DELETE FROM main.` + quoteIdent(t.Name) + ` WHERE ` + key + ` IN (SELECT ` + t.pkList("") + ` FROM ` + del + `)`,
			`DELETE FROM main.` + quoteIdent(t.Name) + ` WHERE ` + key + ` IN (SELECT ` + t.pkList("") + ` FROM ` + up + `)`,
			`INSERT INTO main.` + quoteIdent(t.Name) + ` (` + t.colList("") + `) SELECT ` + t.colList("") + ` FROM ` + up,
		}
		for _, s := range stmts {
			if _, err := tx.ExecContext(ctx, s); err != nil {
				return fmt.Errorf("apply %s: %w", t.Name, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `DETACH DATABASE d`)
	return err
}

// readDeltaMeta returns delta_meta of an uncompressed delta file.
func readDeltaMeta(ctx context.Context, path string) (map[string]string, error) {
	db, err := openRaw(path, true)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM delta_meta`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
