package importer

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

func TestPostgresSemesterSnapshot(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	fixture, err := os.ReadFile("../../tests/fixtures/static-loader-snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	semesters, err := LoadSemesters(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(semesters) != 1 || semesters[0].JwID != 401 || semesters[0].NameCN != "Fixture semester" || semesters[0].Code != "202501" {
		t.Fatalf("mapping: %+v", semesters)
	}
	// Exercise multiple batches using the same ORM write path.
	for i := 0; i < 1001; i++ {
		semesters = append(semesters, Semester{JwID: int64(10000 + i), NameCN: fmt.Sprintf("semester %d", i), Code: fmt.Sprint(i)})
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	var first map[int64]int64
	if err = Transaction(t.Context(), db, func(tx *gorm.DB) error { var err error; first, err = UpsertSemesters(tx, semesters); return err }); err != nil {
		t.Fatal(err)
	}
	if len(first) != 1002 || first[401] == 0 {
		t.Fatalf("IDs: %d", len(first))
	}
	var before string
	if err = db.Raw(`SELECT xmin::text FROM "Semester" WHERE "jwId"=401`).Scan(&before).Error; err != nil {
		t.Fatal(err)
	}
	if err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		ids, err := UpsertSemesters(tx, semesters)
		if ids[401] != first[401] || len(ids) != len(first) {
			t.Fatal("replay changed IDs")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var after string
	if err = db.Raw(`SELECT xmin::text FROM "Semester" WHERE "jwId"=401`).Scan(&after).Error; err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("unchanged replay rewrote row")
	}
	semesters[0].NameCN = "updated semester"
	rollback := errors.New("rollback")
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		if _, err := UpsertSemesters(tx, semesters); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var row Semester
	if err = db.First(&row, `"jwId" = ?`, 401).Error; err != nil {
		t.Fatal(err)
	}
	if row.NameCN != "Fixture semester" {
		t.Fatal("rollback changed semester")
	}
	if err = Transaction(t.Context(), db, func(tx *gorm.DB) error { _, err := UpsertSemesters(tx, semesters); return err }); err != nil {
		t.Fatal(err)
	}
	if err = db.First(&row, `"jwId" = ?`, 401).Error; err != nil || row.NameCN != "updated semester" || row.ID != first[401] {
		t.Fatalf("update %+v %v", row, err)
	}
}
