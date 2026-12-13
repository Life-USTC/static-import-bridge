package snapshot

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestAcademicFingerprint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	apply := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	apply(`CREATE TABLE metadata(key,value);INSERT INTO metadata VALUES('generated_at','first');
 CREATE TABLE upstream_fetches(status);INSERT INTO upstream_fetches VALUES(1);
 CREATE TABLE young_events(payload);INSERT INTO young_events VALUES('first');
 CREATE TABLE stable(value); INSERT INTO stable VALUES(1);
 CREATE TABLE academic(payload);INSERT INTO academic VALUES(zeroblob(16384));`)
	source, err := OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	key := func() Fingerprints { return source.AcademicFingerprints(t.Context()) }
	var supported bool
	if err = db.QueryRow("SELECT sqlite_compileoption_used('ENABLE_DBSTAT_VTAB')").Scan(&supported); err != nil {
		t.Fatal(err)
	}
	first := key()
	if !supported {
		if first != nil {
			t.Error("unsupported SQLite build enabled reuse")
		}
		return
	}
	if first == nil {
		t.Fatal("omitted supported SQLite fingerprint")
	}
	apply("UPDATE metadata SET value='second';UPDATE upstream_fetches SET status=0;UPDATE young_events SET payload='next'")
	if !key().Equal(first) {
		t.Fatal("unrelated updates invalidated academic reuse")
	}
	apply("UPDATE academic SET payload=zeroblob(16383)||'x'")
	second := key()
	if second == nil || second.Equal(first) {
		t.Fatal("lost an overflow-page edit")
	}
	if !first.SameTables(second, "stable") || first.SameTables(second, "stable", "academic") {
		t.Fatal("incorrect per-table comparison")
	}
	apply("ALTER TABLE academic ADD COLUMN added")
	if key().Equal(second) {
		t.Fatal("schema changes are not reusable")
	}
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if source.AcademicFingerprints(cancelCtx) != nil {
		t.Fatal("canceled scan produced a reuse key")
	}
	if err = os.WriteFile(path+"-wal", []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if key() != nil {
		t.Fatal("reused a database with uncheckpointed writes")
	}
}

func TestFingerprintRequiresVerifiedTables(t *testing.T) {
	var missing Fingerprints
	before := Fingerprints{"a": "x", "b": "y"}
	after := Fingerprints{"a": "x", "b": "z", "c": "y"}
	if missing.Equal(nil) || missing.SameTables(nil, "a") || before.SameTables(nil, "missing") || before.SameTables(after) || before.SameTables(after, "c") {
		t.Error("accepted missing inventory or ignored an added table")
	}
	if !before.SameTables(after, "a", "missing") {
		t.Error("identical subset was rejected")
	}
}
