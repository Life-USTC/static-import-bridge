package snapshot

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"testing"
)

func TestScheduleFingerprints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slots.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`PRAGMA page_size=512;
 CREATE TABLE ` + ScheduleTable + `(store_id INTEGER PRIMARY KEY, semester_id, periods, other);
 WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<450)
 INSERT INTO ` + ScheduleTable + ` SELECT n,
 CASE WHEN n<=100 THEN 1 WHEN n<=300 THEN n%2+2 ELSE 4 END, 3, zeroblob(65) FROM seq;`)
	d, err := OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	keys := func() map[int64]string {
		return d.ScheduleFingerprints(t.Context(), d.AcademicFingerprints(t.Context()))
	}
	if d.ScheduleFingerprints(t.Context(), nil) != nil {
		t.Fatal("missing source inventory")
	}
	first := keys()
	var supported bool
	if err := db.QueryRow("SELECT sqlite_compileoption_used('ENABLE_DBSTAT_VTAB')").Scan(&supported); err != nil {
		t.Fatal(err)
	}
	if !supported {
		if first != nil {
			t.Fatal("unsupported SQLite build returned slot keys")
		}
		return
	}
	if len(first) != 4 || first[2] != first[3] || first[1] == first[4] || !maps.Equal(first, keys()) {
		t.Fatal("unstable ranges or lost interleaved terms")
	}
	exec("UPDATE " + ScheduleTable + " SET periods=4 WHERE store_id=200")
	next := keys()
	if len(next) != 4 || first[1] != next[1] || first[4] != next[4] || first[2] == next[2] || first[3] == next[3] {
		t.Fatal("edit did not invalidate exactly the overlapping range")
	}
	exec("DELETE FROM " + ScheduleTable + " WHERE store_id=55")
	removed := keys()
	if len(removed) != 4 || removed[1] == first[1] {
		t.Fatal("deleted slot reused")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if d.ScheduleFingerprints(ctx, d.AcademicFingerprints(t.Context())) != nil {
		t.Fatal("canceled operation retained state")
	}
	exec("UPDATE " + ScheduleTable + " SET other=zeroblob(8192) WHERE store_id=200")
	if keys() != nil {
		t.Fatal("unsafe overflow page reuse")
	}
	exec("UPDATE " + ScheduleTable + " SET other=NULL,semester_id='3x' WHERE store_id=200")
	if keys() != nil {
		t.Fatal("ambiguous semester reused")
	}
	// SQLite 3.55 rejects adding a rowid alias via ALTER TABLE. Older
	// snapshots can still declare one when the table is created.
	recreate := func(column string) {
		t.Helper()
		exec("DROP TABLE " + ScheduleTable + "; CREATE TABLE " + ScheduleTable +
			"(store_id INTEGER PRIMARY KEY, semester_id, " + column + " INTEGER); INSERT INTO " + ScheduleTable + " VALUES(1,1,42)")
	}
	recreate("source_id")
	if ordinary := keys(); len(ordinary) != 1 || ordinary[1] == "" {
		t.Fatal("ordinary single-row table should be reusable")
	}
	recreate("_RoWiD_")
	if keys() != nil {
		t.Fatal("shadowed row identity reused")
	}
	exec("DROP TABLE " + ScheduleTable + ";CREATE TABLE " + ScheduleTable + "(store_id INTEGER PRIMARY KEY,semester_id) WITHOUT ROWID; INSERT INTO " + ScheduleTable + " VALUES(1,1)")
	if keys() != nil {
		t.Fatal("WITHOUT ROWID table reused")
	}
}
