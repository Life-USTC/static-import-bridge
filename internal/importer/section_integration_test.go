package importer

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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
		p := OfficialProfile{
			CourseBuild: CourseBuild{JwID: 101}, CourseJwID: builds[0].CourseJwID,
			SemesterJwID: 401, document: `{"preserve":true}`,
		}
		var before string
		for _, step := range []struct {
			name                                                string
			profileChanged, semesterChanged, conflict, combined bool
		}{
			{"unmodified profiles", false, true, false, false},
			{"profile only", true, false, false, false},
			{"ambiguous profile", true, true, true, false},
			{"same section and new profile", true, true, false, true},
			{"repeat both", true, true, false, true},
		} {
			plan := academicPlan{Sections: []SectionBuild{builds[0]}, Profiles: CatalogProfiles{Sections: []OfficialProfile{p}}}
			if step.conflict {
				plan.Profiles.SectionIdentityConflicts = 1
			}
			changed := map[string]bool{semesterGroup(401): step.semesterChanged, officialProfilesGroup: step.profileChanged}
			scope, err := plan.writeSections(tx, refs, Completeness{}, changed)
			if err != nil {
				return err
			}
			if scope.wroteProfiles != step.combined || step.semesterChanged && scope.ids[101] != id {
				t.Fatalf("%s: unexpected write scope %+v", step.name, scope)
			}
			var row struct{ Position, Profile string }
			if err := tx.Model(&Section{}).Select(`ctid::text AS position, COALESCE("officialProfile"->>'preserve','') AS profile`).Where("id = ?", id).Scan(&row).Error; err != nil {
				return err
			}
			if !step.combined {
				if row.Profile != "" {
					t.Fatalf("%s: unexpected profile update", step.name)
				}
				continue
			}
			if row.Profile != "true" || before != "" && row.Position != before {
				t.Fatalf("%s: profile or unchanged row position changed: %+v", step.name, row)
			}
			before = row.Position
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
		checkSectionBatches(t, tx, section.CourseID, *section.SemesterID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkSectionBatches(t *testing.T, tx *gorm.DB, course, semester int64) {
	t.Helper()
	rollback := errors.New("discard section batches")
	err := tx.Transaction(func(db *gorm.DB) error {
		rows := make([]Section, 251)
		profiles := make(map[int64]*OfficialProfile, len(rows))
		for i := range rows {
			key := int64(9000000 - i)
			rows[i] = Section{JwID: key, CourseID: course, SemesterID: &semester, Code: fmt.Sprintf("section-%d", i)}
			profiles[key] = &OfficialProfile{document: fmt.Sprintf(`{"key":%d}`, key)}
		}
		remark, graduate, credits := `{东区, "A"\B}`, false, 0.25
		rows[0].Remark, rows[0].GraduateAndPostgraduate, rows[0].Credits = &remark, &graduate, &credits
		rows[0].CatalogAdminClasses = []CatalogClassName{{NameCN: "班级"}}
		rows[0].ScheduleJsonParams = []snapshot.Row{{"text": remark}}
		rows[0].SuggestScheduleWeeks = []int64{1, 16}
		rows[0].DateTimePlacePersonText = []string{"NULL", remark}
		rows[1].CatalogAdminClasses = []CatalogClassName{}
		rows[1].ScheduleJsonParams = []snapshot.Row{}
		rows[1].SuggestScheduleWeeks = []int64{}
		rows[1].DateTimePlacePersonText = []string{}
		ids, err := upsertProfiledSections(db, rows, profiles)
		if err != nil {
			return err
		}
		// Mix one changed row with unchanged conflicts in the first batch.
		rows[1].Code = "changed"
		replay, err := upsertProfiledSections(db, rows, profiles)
		if err != nil {
			return err
		}
		if !maps.Equal(ids, replay) || len(ids) != len(rows) {
			t.Fatal("mixed section replay changed identities")
		}
		var saved []Section
		first, last := rows[len(rows)-1].JwID, rows[0].JwID
		if err := db.Where(`"jwId" BETWEEN ? AND ?`, first, last).Order("id").Find(&saved).Error; err != nil {
			return err
		}
		if len(saved) != len(rows) {
			t.Fatalf("stored %d sections, expected %d", len(saved), len(rows))
		}
		for i := range rows {
			rows[i].ID = ids[rows[i].JwID]
			if !reflect.DeepEqual(saved[i], rows[i]) {
				t.Fatalf("section %d fields or identity order changed", rows[i].JwID)
			}
		}
		var matches int64
		if err := db.Model(&Section{}).Where(`"jwId" BETWEEN ? AND ? AND "officialProfile"->>'key' = "jwId"::text`, first, last).Count(&matches).Error; err != nil {
			return err
		}
		if matches != int64(len(rows)) {
			t.Fatal("profile attached to the wrong section")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}
