package importer

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

func TestAssignmentChildValues(t *testing.T) {
	source, err := snapshot.OpenDatabase(academicFixture(t, `
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_teacherLessonType ADD COLUMN id;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_teacherLessonType VALUES(1,31,401,10),(2,31,401,12);
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_title ADD COLUMN id;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_title VALUES(3,31,401,NULL),(4,31,401,5);
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_adminclasses ADD COLUMN id;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_adminclasses VALUES
 (5,21,401,8),(6,21,401,'bad'),(7,21,401,9),(8,21,401,8),(9,NULL,401,10);
`))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	items, classes, err := LoadTeacherAssignments(t.Context(), source, map[int64]bool{101: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].LessonTypeJwID == nil || *items[0].LessonTypeJwID != 10 || items[0].TitleJwID != nil {
		t.Fatalf("first lesson type and title: %+v", items)
	}
	if !slices.Equal(classes, []AdminClassSectionPair{{8, 101}, {9, 101}, {8, 101}}) {
		t.Fatalf("admin class source order: %+v", classes)
	}
}

func TestAssignmentProjectionRespectsParentAndScope(t *testing.T) {
	source, err := snapshot.OpenDatabase(academicFixture(t, `
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList ADD COLUMN role;
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList ADD COLUMN weekIndicesMsg;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList VALUES
 (21,32,NULL,302,NULL,' Second ','CODE-2',2.5,' assistant ',' 1-3 '),
 (999,33,401,NULL,NULL,'unmatched',NULL,NULL,NULL,NULL),
 (21,34,401,NULL,NULL,'   ',NULL,NULL,NULL,NULL);
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_weekIndices ADD COLUMN value;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_weekIndices VALUES
 (1,32,401,2),(2,32,401,1),(3,32,401,2);
`))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	items, _, err := LoadTeacherAssignments(t.Context(), source, map[int64]bool{101: true})
	if err != nil || len(items) != 2 {
		t.Fatalf("expected two named assignments, got %d: %v", len(items), err)
	}
	first, second := items[0], items[1]
	if first.TeacherJwID != 301 || first.NameCN == nil || *first.NameCN != "Fixture teacher" || first.Role != nil || first.WeekIndices == nil || len(first.WeekIndices) != 0 {
		t.Fatalf("first assignment: %+v", first)
	}
	if second.NameCN == nil || second.Code == nil || second.Role == nil || second.WeekIndicesMsg == nil || second.Period == nil {
		t.Fatalf("lost projected fields: %+v", second)
	}
	if second.TeacherJwID != 302 || *second.NameCN != "Second" || *second.Code != "CODE-2" || *second.Role != "assistant" ||
		*second.WeekIndicesMsg != "1-3" || *second.Period != 2.5 || !slices.Equal(second.WeekIndices, []int64{2, 1, 2}) {
		t.Fatalf("second assignment: %+v", second)
	}
}

func TestPostgresLargeJoinSet(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_OWNER_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL owner not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Only this synthetic stack-depth probe needs TEMP and SET privileges.
	// The actual relationship writes are tested with the restricted role.
	err = db.Transaction(func(tx *gorm.DB) error {
		const table = "StaticJoinPairProbe"
		for _, stmt := range []string{
			`CREATE TEMP TABLE "StaticJoinPairProbe" ("A" int, "B" int, PRIMARY KEY ("A", "B")) ON COMMIT DROP`,
			`INSERT INTO "StaticJoinPairProbe" VALUES (1, 1), (1, 999999), (2000, 1)`,
			`SET LOCAL max_stack_depth = '100kB'`,
		} {
			if err := tx.Exec(stmt).Error; err != nil {
				return err
			}
		}
		scope := make([]int64, 1_000)
		pairs := make([]joinPair, 6_000)
		for i := range scope {
			scope[i] = int64(i + 1)
		}
		for i := range pairs {
			pairs[i] = joinPair{A: scope[i/6], B: int64(i + 1)}
		}
		for _, desired := range [][]joinPair{pairs, pairs, nil} {
			if err := syncPairs(tx, table, "A", scope, desired); err != nil {
				return err
			}
			var count int64
			if err := tx.Table(table).Count(&count).Error; err != nil {
				return err
			}
			if count != int64(len(desired)+1) {
				t.Fatalf("got %d rows for %d scoped links and one retained link", count, len(desired))
			}
			if err := tx.Table(table).Where(`"A"=2000 AND "B"=1`).Count(&count).Error; err != nil || count != 1 {
				t.Fatalf("out-of-scope relationship lost: %d, %v", count, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostgresRelationScope(t *testing.T) {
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
		courses, err := UpsertCourses(tx, []CourseBuild{{JwID: 901, Code: "REL", NameCN: "relation fixture"}}, nil, false)
		if err != nil {
			return err
		}
		sections := []Section{{JwID: 902, Code: "REL1", CourseID: courses[901]}, {JwID: 903, Code: "REL2", CourseID: courses[901]}}
		if err = tx.Create(&sections).Error; err != nil {
			return err
		}
		teachers, err := UpsertTeachers(tx, []Teacher{{JwID: 904, NameCN: "relation teacher"}}, nil)
		if err != nil {
			return err
		}
		sectionIDs := map[int64]int64{902: sections[0].ID, 903: sections[1].ID}
		pairs := []SectionTeacherPair{{902, 904}, {902, 904}, {903, 904}}
		if err = WriteSectionTeachers(tx, pairs, sectionIDs, teachers, mapValues(sectionIDs)); err != nil {
			return err
		}
		var original SectionTeacher
		if err = tx.Where(`"sectionId" = ?`, sections[0].ID).First(&original).Error; err != nil {
			return err
		}
		const sequence = `SELECT currval(pg_get_serial_sequence('"SectionTeacher"', 'id'))`
		var before, after int64
		if err = tx.Raw(sequence).Scan(&before).Error; err != nil {
			return err
		}
		if err = WriteSectionTeachers(tx, nil, sectionIDs, teachers, []int64{sections[0].ID}); err != nil {
			return err
		}
		var outside SectionTeacher
		if err = tx.Where(`"sectionId" = ?`, sections[1].ID).First(&outside).Error; err != nil {
			return err
		}
		if outside.RetiredAt != nil {
			t.Fatal("out-of-scope relation retired")
		}
		var count int64
		if err = tx.Table("_SectionTeachers").Where(`"A" = ?`, sections[1].ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			t.Fatal("out-of-scope legacy link deleted")
		}
		if err = WriteSectionTeachers(tx, pairs, sectionIDs, teachers, mapValues(sectionIDs)); err != nil {
			return err
		}
		var restored SectionTeacher
		if err = tx.Where(`"sectionId" = ?`, sections[0].ID).First(&restored).Error; err != nil {
			return err
		}
		if err = tx.Raw(sequence).Scan(&after).Error; err != nil {
			return err
		}
		if restored.ID != original.ID || restored.RetiredAt != nil || before != after {
			t.Fatalf("changed the comment target or consumed another ID on replay: %d/%d, %d/%d", original.ID, restored.ID, before, after)
		}
		classes, err := UpsertAdminClasses(tx, []AdminClass{{JwID: 905, NameCN: "relation class"}})
		if err != nil {
			return err
		}
		if err = WriteAdminClassSections(tx, []AdminClassSectionPair{{905, 902}, {905, 902}, {905, 903}}, sectionIDs, classes); err != nil {
			return err
		}
		if err = WriteAdminClassSections(tx, nil, map[int64]int64{902: sections[0].ID}, classes); err != nil {
			return err
		}
		if err = tx.Table("_SectionAdminClasses").Where(`"B" = ?`, sections[1].ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			t.Fatal("out-of-scope admin link deleted")
		}
		period := 1.25
		assignments := []TeacherAssignmentBuild{{SectionJwID: 902, TeacherJwID: 904, TeacherAssignment: TeacherAssignment{Period: &period, WeekIndices: []int64{1, 3}}}, {SectionJwID: 902, TeacherJwID: 904}}
		if err = WriteTeacherAssignments(tx, assignments, sectionIDs, teachers, nil, nil); err != nil {
			return err
		}
		var rows []TeacherAssignment
		if err = tx.Where(`"sectionId" = ?`, sections[0].ID).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].Period == nil || *rows[0].Period != period || len(rows[0].WeekIndices) != 2 {
			t.Fatal("assignment dedup/JSON/precision")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Exercise more than one scope query and update batch. PostgreSQL changes
// ctid on every UPDATE, including unchanged assignments in the same transaction.
func TestPostgresAssignmentReplay(t *testing.T) {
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
	rollback := errors.New("roll back replay fixture")
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courses, err := UpsertCourses(tx, []CourseBuild{{JwID: 29001, Code: "ASSIGN", NameCN: "replay fixture"}}, nil, false)
		if err != nil {
			return err
		}
		teachers, err := UpsertTeachers(tx, []Teacher{{JwID: 29002, NameCN: "fixture"}}, nil)
		if err != nil {
			return err
		}
		sections := make([]Section, 1003)
		for i := range sections {
			sections[i] = Section{JwID: int64(30000 + i), Code: fmt.Sprintf("ASSIGN-%d", i), CourseID: courses[29001]}
		}
		if err := tx.CreateInBatches(&sections, 100).Error; err != nil {
			return err
		}
		ids := map[int64]int64{}
		builds := make([]TeacherAssignmentBuild, len(sections))
		period := 1.25
		for i, row := range sections {
			ids[row.JwID] = row.ID
			builds[i] = TeacherAssignmentBuild{SectionJwID: row.JwID, TeacherJwID: 29002, TeacherAssignment: TeacherAssignment{Period: &period, WeekIndices: []int64{1, 3}}}
		}
		type version struct {
			TeacherAssignment
			Version string
		}
		read := func() []version {
			t.Helper()
			var rows []version
			if err := tx.Model(&TeacherAssignment{}).Select("*,ctid::text AS version").Where(`"teacherId"=?`, teachers[29002]).Order(`"sectionId"`).Find(&rows).Error; err != nil {
				t.Fatal(err)
			}
			return rows
		}
		write := func(rows []TeacherAssignmentBuild, scope map[int64]int64) error {
			return WriteTeacherAssignments(tx, rows, scope, teachers, nil, nil)
		}
		if err := write(builds, ids); err != nil {
			return err
		}
		before := read()
		if len(before) != len(builds) {
			t.Fatalf("expected %d rows, got %d", len(builds), len(before))
		}
		if err := write(builds, ids); err != nil {
			return err
		}
		if !reflect.DeepEqual(read(), before) {
			t.Fatal("replay changed assignment IDs, fields or row versions")
		}

		for i := range 502 {
			builds[i].Period = nil
			builds[i].WeekIndices = nil
		}
		builds[0].WeekIndices = []int64{}
		delete(ids, sections[1002].JwID) // outside this import
		if err := write(builds[:1001], ids); err != nil {
			return err
		}
		after := read()
		if len(after) != 1002 || !reflect.DeepEqual(after[1001], before[1002]) {
			t.Fatal("incorrect stale or outside-scope assignment")
		}
		for i, row := range after[:1001] {
			if row.ID != before[i].ID || !reflect.DeepEqual(row.Period, builds[i].Period) || !reflect.DeepEqual(row.WeekIndices, builds[i].WeekIndices) {
				t.Fatalf("assignment identity or nullable values changed at %d", i)
			}
			if (row.Version == before[i].Version) != (i >= 502) {
				t.Fatalf("unexpected row rewrite at %d", i)
			}
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&Section{}).Where(`"jwId"=?`, 30000).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("replay rollback left section: count=%d err=%v", count, err)
	}
}
