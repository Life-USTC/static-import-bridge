package importer

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

func TestPostgresSectionSnapshot(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../tests/fixtures/static-loader-snapshot.sql")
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
	courses, parents, err := LoadCourses(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	semesters, err := LoadSemesters(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	infra, err := LoadInfrastructure(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	builds, _, err := LoadSections(t.Context(), source, 401, parents, nil)
	if err != nil || len(builds) != 1 {
		t.Fatalf("sections %+v %v", builds, err)
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courseIDs, err := UpsertCourses(tx, courses, nil, false)
		if err != nil {
			return err
		}
		semesterIDs, err := UpsertSemesters(tx, semesters)
		if err != nil {
			return err
		}
		campusIDs, err := UpsertCampuses(tx, infra.Campuses)
		if err != nil {
			return err
		}
		typeIDs, err := UpsertRoomTypes(tx, infra.RoomTypes)
		if err != nil {
			return err
		}
		refs := SectionReferences{Courses: courseIDs, Semesters: semesterIDs, Campuses: campusIDs, RoomTypes: typeIDs}
		builds[0].DateTimePlacePersonText = []string{"Place"}
		builds[0].SuggestScheduleWeeks = []int64{1, 3}
		builds[0].ScheduleJsonParams = []snapshot.Row{{"test": true}}
		ids, err := UpsertSections(tx, builds, refs)
		if err != nil {
			return err
		}
		id := ids[101]
		if id == 0 {
			t.Fatal("section ID missing")
		}
		if err = tx.Exec(`UPDATE "Section" SET "officialProfile"='{"preserve":true}'::jsonb WHERE id=?`, id).Error; err != nil {
			return err
		}
		var section Section
		if err = tx.First(&section, "id = ?", id).Error; err != nil {
			return err
		}
		if section.CourseID != courseIDs[builds[0].CourseJwID] || section.SemesterID == nil || *section.SemesterID != semesterIDs[401] || len(section.SuggestScheduleWeeks) != 2 || len(section.DateTimePlacePersonText) != 1 || len(section.ScheduleJsonParams) != 1 {
			t.Fatalf("section %+v", section)
		}
		replay, err := UpsertSections(tx, builds, refs)
		if err != nil {
			return err
		}
		if replay[101] != id {
			t.Fatal("section ID changed")
		}
		builds[0].DateTimePlacePersonText = nil
		builds[0].SuggestScheduleWeeks = nil
		builds[0].ScheduleJsonParams = nil
		if _, err = UpsertSections(tx, builds, refs); err != nil {
			return err
		}
		var persisted struct {
			Profile string
			Nulls   bool
		}
		if err = tx.Raw(`SELECT "officialProfile"::text AS profile, ("suggestScheduleWeeks" IS NULL AND "scheduleJsonParams" IS NULL AND "dateTimePlacePersonText" IS NULL) AS nulls FROM "Section" WHERE id=?`, id).Scan(&persisted).Error; err != nil {
			return err
		}
		var profile map[string]bool
		if json.Unmarshal([]byte(persisted.Profile), &profile) != nil || !profile["preserve"] || !persisted.Nulls {
			t.Fatal("profile or null semantics changed")
		}
		if _, err = UpsertSections(tx, builds, SectionReferences{}); err == nil {
			t.Fatal("missing course reference accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
