package importer

import (
	"slices"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestSectionFieldPrecedence(t *testing.T) {
	lesson := snapshot.Row{"id": int64(1), "code": "S1", "semester_id": int64(401), "stdCount": int64(20), "limitCount": int64(30), "period": int64(48), "credits": 1.5}
	children := sectionCatalog{course: 201, classes: []CatalogClassName{{NameCN: "Class"}}, people: []string{"Place", ""}}
	schedule := mapScheduleLesson(snapshot.Row{"id": int64(1)})
	required := mapRequiredPeriods(snapshot.Row{"total": 1.5, "weeks": int64(16), "periodsPerWeek": 2.5})
	section, err := mapSection(lesson, schedule, required, []int64{1}, nil, children)
	if err != nil || section == nil {
		t.Fatal(err)
	}
	if section.StdCount != nil || section.LimitCount != nil {
		t.Fatal("present JW lesson fell back to catalog counts")
	}
	if section.ActualPeriods == nil || *section.ActualPeriods != 1.5 || section.PeriodsPerWeek == nil || *section.PeriodsPerWeek != 2.5 {
		t.Fatal("period precision/fallback")
	}
	if len(section.CatalogAdminClasses) != 1 || section.CatalogAdminClasses[0].NameEN != nil || len(section.SuggestScheduleWeeks) != 1 || len(section.DateTimePlacePersonText) != 1 {
		t.Fatal("JSON mapping")
	}
	section, err = mapSection(lesson, nil, sectionPeriods{}, nil, nil, children)
	if err != nil || section.StdCount == nil || *section.StdCount != 20 || section.ActualPeriods == nil || *section.ActualPeriods != 48 {
		t.Fatal("catalog fallback")
	}
	children.classes = []CatalogClassName{{}}
	if _, err = mapSection(lesson, nil, sectionPeriods{}, nil, nil, children); err == nil {
		t.Fatal("nameless catalog class accepted")
	}
}

func TestMatchingSectionProfiles(t *testing.T) {
	a := OfficialProfile{CourseBuild: CourseBuild{JwID: 101}, CourseJwID: 20, SemesterJwID: 4}
	b := OfficialProfile{CourseBuild: CourseBuild{JwID: 102}, CourseJwID: 21, SemesterJwID: 5}
	sections := []SectionBuild{
		{Section: Section{JwID: 101}, CourseJwID: 20, SemesterJwID: 4},
		{Section: Section{JwID: 102}, CourseJwID: 21, SemesterJwID: 5},
	}
	profiles := []OfficialProfile{b, a}
	semesters := map[int64]int64{4: 40, 5: 50}
	byID := matchingSectionProfiles(sections, profiles, semesters)
	if byID[101] != &profiles[1] || byID[102] != &profiles[0] {
		t.Fatal("profile selection depended on input order")
	}
	wrongLesson, wrongCourse, wrongSemester := b, b, b
	wrongLesson.JwID++
	wrongCourse.CourseJwID++
	wrongSemester.SemesterJwID++
	for _, rows := range [][]OfficialProfile{nil, {a}, {a, a}, {a, b, b}, {a, wrongLesson}, {a, wrongCourse}, {a, wrongSemester}} {
		if matchingSectionProfiles(sections, rows, semesters) != nil {
			t.Fatal("incomplete or conflicting profile source bypassed database reconciliation")
		}
	}
	semesters[5] = 0
	if matchingSectionProfiles(sections, profiles, semesters) != nil {
		t.Fatal("unresolved semester bypassed database reconciliation")
	}
}

func TestWeekListPresenceAndOrder(t *testing.T) {
	source, err := snapshot.OpenDatabase(academicFixture(t, `
 CREATE TABLE week_item(parent_store_id, value);
 INSERT INTO week_item VALUES (1,'4'),(1,'bad'),(2,'bad'),(1,1),(1,4),(3,NULL),('invalid',10);
 CREATE TABLE sparse_week(parent_store_id);
 INSERT INTO sparse_week VALUES (7);
 `))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	items, err := groupedIntegers(t.Context(), source, "week_item", "value")
	if err != nil || len(items) != 3 || !slices.Equal(items[1], []int64{4, 1, 4}) || items[2] == nil || len(items[2]) != 0 || items[3] == nil || items[4] != nil {
		t.Fatalf("week values: %+v %v", items, err)
	}
	sparse, err := groupedIntegers(t.Context(), source, "sparse_week", "value")
	if err != nil || sparse[7] == nil || len(sparse[7]) != 0 {
		t.Fatalf("sparse weeks: %+v %v", sparse, err)
	}
	if _, err = groupedIntegers(t.Context(), source, "week_item; SELECT 1", "value"); err == nil {
		t.Fatal("invalid table name")
	}
	if _, err = groupedIntegers(t.Context(), source, "week_item", "value, parent_store_id"); err == nil {
		t.Fatal("invalid child field name")
	}
}

func TestSectionCatalogParentSelection(t *testing.T) {
	source, err := snapshot.OpenDatabase(academicFixture(t, `
ALTER TABLE catalog_teach_lesson_list_for_teach_adminClasses ADD COLUMN cn;
ALTER TABLE catalog_teach_lesson_list_for_teach_adminClasses ADD COLUMN en;
INSERT INTO catalog_teach_lesson_list_for_teach_adminClasses VALUES
 (1,11,401,' Class A ',NULL),(2,11,401,'Class B',' B '),(3,11,401,'Class A',NULL),(4,12,401,NULL,NULL);
INSERT INTO jw_ws_schedule_table_datum_result_lessonList VALUES(105,22,401,29,99,100,101);
INSERT INTO catalog_teach_lesson_list_for_teach_course VALUES (11,202,'LATER','Later course');
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_requiredPeriodInfo ADD COLUMN theory;
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_requiredPeriodInfo ADD COLUMN test;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_requiredPeriodInfo VALUES(10,21,401,2.5,NULL),(11,21,401,8,9);
ALTER TABLE catalog_teach_lesson_list_for_teach_courseCategory ADD COLUMN cn;
INSERT INTO catalog_teach_lesson_list_for_teach_courseCategory VALUES (1,11,401,NULL),(2,11,401,'Later');
ALTER TABLE catalog_teach_lesson_list_for_teach_examMode ADD COLUMN cn;
INSERT INTO catalog_teach_lesson_list_for_teach_examMode VALUES(1,11,401,' Exam '),(2,11,401,'Later');
CREATE INDEX reverse_names ON catalog_teach_lesson_list_for_teach_examMode(parent_store_id,cn DESC);
ALTER TABLE catalog_teach_lesson_list_for_teach_openDepartment ADD COLUMN code;
INSERT INTO catalog_teach_lesson_list_for_teach_openDepartment VALUES(3,11,401,NULL),(4,11,401,'Later');
INSERT INTO catalog_teach_lesson_list_for_teach_dateTimePlacePersonText VALUES(5,11,401);
ALTER TABLE catalog_teach_lesson_list_for_teach_teacherAssignmentList ADD COLUMN cn;
INSERT INTO catalog_teach_lesson_list_for_teach_teacherAssignmentList VALUES(6,11,401,' First '),(7,11,401,'Second'),(8,11,401,'First'),(9,NULL,401,'First');
CREATE INDEX reverse_teachers ON catalog_teach_lesson_list_for_teach_teacherAssignmentList(parent_store_id,cn DESC);
`))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	courses, parents, err := LoadCourses(t.Context(), source)
	if err != nil || len(courses) != 1 || parents[11] != 201 || courses[0].Category != nil {
		t.Fatalf("first course and category rows: %+v %+v %v", courses, parents, err)
	}
	teachers := map[TeacherNameKey]int64{{101, "First"}: 23, {101, "Second"}: 44}
	sections, pairs, err := LoadSections(t.Context(), source, 401, parents, teachers)
	if err != nil || len(sections) != 1 {
		t.Fatalf("sections: %+v %v", sections, err)
	}
	s := sections[0]
	if s.RoomTypeJwID == nil || *s.RoomTypeJwID != 27 || s.StdCount == nil || *s.StdCount != 20 || s.LimitCount == nil || *s.LimitCount != 30 {
		t.Fatalf("wrong lesson linked to section: %+v", s)
	}
	classes := s.CatalogAdminClasses
	if len(classes) != 3 || classes[0].NameCN != "Class A" || classes[0].NameEN != nil || classes[2] != classes[0] ||
		classes[1].NameCN != "Class B" || classes[1].NameEN == nil || *classes[1].NameEN != "B" {
		t.Fatalf("catalog classes: %+v", classes)
	}
	if s.TheoryPeriods == nil || *s.TheoryPeriods != 2.5 || s.TestPeriods != nil {
		t.Fatalf("first period information: %+v", s)
	}
	if s.CourseJwID != 201 || s.ExamModeName == nil || *s.ExamModeName != "Exam" || s.OpenDepartmentCode != nil || s.TeachLanguageName != nil {
		t.Fatalf("first names including blank fields: %+v", s)
	}
	if s.DateTimePlacePersonText == nil || len(s.DateTimePlacePersonText) != 0 || !slices.Equal(pairs, []SectionTeacherPair{{101, 23}, {101, 44}, {101, 23}}) {
		t.Fatalf("sparse list and teacher order: %#v %+v", s.DateTimePlacePersonText, pairs)
	}
}
