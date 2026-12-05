package importer

import (
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresCoursePrecedence(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		category := "Test course category"
		ids, err := UpsertLookups(tx, CourseCategory, []Lookup{{NameCN: category}}, nil)
		if err != nil {
			return err
		}
		lookups := map[LookupKind]map[string]int64{CourseCategory: ids}
		build := CourseBuild{JwID: 55, Code: "TEST.55", NameCN: "Official course", Category: &category}
		first, err := UpsertCourses(tx, []CourseBuild{build}, lookups, true)
		if err != nil {
			return err
		}
		build.NameCN = "Semester course"
		second, err := UpsertCourses(tx, []CourseBuild{build}, lookups, false)
		if err != nil {
			return err
		}
		if first[55] != second[55] || first[55] == 0 {
			t.Fatal("course identity changed")
		}
		build.NameCN = "Must not replace semester course"
		if _, err = UpsertCourses(tx, []CourseBuild{build}, lookups, true); err != nil {
			return err
		}
		var row Course
		if err = tx.First(&row, `"jwId" = ?`, 55).Error; err != nil {
			return err
		}
		if row.NameCN != "Semester course" || row.OfficialOnly || row.CategoryID == nil || *row.CategoryID != ids[category] {
			t.Fatalf("course precedence %+v", row)
		}
		build.JwID = 56
		build.Code = "TEST.56"
		if _, err = UpsertCourses(tx, []CourseBuild{build}, nil, false); err == nil {
			t.Fatal("missing lookup accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
