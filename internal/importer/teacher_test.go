package importer

import (
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestTeacherIdentityMerge(t *testing.T) {
	english := "Latest English"
	oldEnglish := "Old English"
	department := "CS"
	email := "old@example.test"
	age := int64(30)
	schedule := []TeacherOccurrence{
		{1, 202401, Teacher{JwID: 10, NameCN: "同名", Email: &email, Age: &age}},
		{1, 202501, Teacher{JwID: 10, NameCN: "同名"}},
		{2, 202501, Teacher{JwID: 20, NameCN: "同名"}},
		{2, 202501, Teacher{JwID: 30, NameCN: "同名"}},
		{2, 202501, Teacher{JwID: 30, NameCN: "同名"}}, // A repeated observation cannot repair an ambiguous name.
	}
	catalog := []CatalogTeacherOccurrence{
		{1, 202401, "同名", &oldEnglish, nil},
		{1, 202501, "同名", &english, &department},
		{2, 202501, "同名", &english, &department},
	}
	plan, err := PlanTeachers(schedule, catalog)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Teachers) != 3 || plan.CatalogIDs[TeacherNameKey{1, "同名"}] != 10 {
		t.Fatal("unique identity not resolved")
	}
	if _, exists := plan.CatalogIDs[TeacherNameKey{2, "同名"}]; exists {
		t.Fatal("ambiguous name resolved")
	}
	row := plan.Teachers[0]
	if row.Email == nil || *row.Email != email || row.Age == nil || *row.Age != 30 || row.NameEN == nil || *row.NameEN != english || row.DepartmentCode == nil || *row.DepartmentCode != "CS" {
		t.Fatalf("merged teacher: %+v", row)
	}
	if plan.Teachers[1].NameEN != nil || plan.Teachers[2].DepartmentCode != nil {
		t.Fatal("ambiguous catalog metadata leaked")
	}
}
func TestTeacherMetadataFrequencyAndCollation(t *testing.T) {
	englishA, englishB := "alpha", "beta"
	plan, err := PlanTeachers([]TeacherOccurrence{
		{1, 1, Teacher{JwID: 10, NameCN: "Zed", NameEN: &englishA}},
		{2, 1, Teacher{JwID: 10, NameCN: "Anne", NameEN: &englishB}},
		{3, 1, Teacher{JwID: 10, NameCN: "Anne", NameEN: &englishB}},
		{4, 2, Teacher{JwID: 10, NameCN: "Latest"}},
	}, nil)
	if err != nil || len(plan.Teachers) != 1 || plan.Teachers[0].NameCN != "Latest" || *plan.Teachers[0].NameEN != "beta" {
		t.Fatalf("%+v %v", plan, err)
	}
	plan, err = PlanTeachers([]TeacherOccurrence{{1, 1, Teacher{JwID: 1, NameCN: "z"}}, {2, 1, Teacher{JwID: 1, NameCN: "a"}}}, nil)
	if err != nil || plan.Teachers[0].NameCN != "a" {
		t.Fatal("tie ordering changed")
	}
}

func TestTeacherSnapshotMapping(t *testing.T) {
	source, err := snapshot.OpenDatabase(academicFixture(t, `
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_contactInfo ADD COLUMN email;
ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_contactInfo ADD COLUMN telephone;
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_contactInfo VALUES
 (1,31,401,' first@example.test ',NULL),(2,31,401,'second@example.test','123');
`))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	plan, err := LoadTeachers(t.Context(), source)
	if err != nil || len(plan.Teachers) != 1 {
		t.Fatalf("%+v %v", plan, err)
	}
	teacher := plan.Teachers[0]
	if teacher.JwID != 301 || teacher.NameCN != "Fixture teacher" || teacher.Code == nil || *teacher.Code != "FIXTURE-T" {
		t.Fatalf("%+v", teacher)
	}
	if teacher.Email == nil || *teacher.Email != "first@example.test" || teacher.Telephone != nil {
		t.Fatal("the first contact row must supply all contact fields")
	}
}

func TestTeacherCollationWireParity(t *testing.T) {
	// Golden minima from the existing JavaScript localeCompare runtime.
	for _, pair := range [][2]string{{"张", "李"}, {"e", "é"}, {"a", "A"}, {"10", "2"}} {
		plan, err := PlanTeachers([]TeacherOccurrence{{1, 1, Teacher{JwID: 1, NameCN: pair[0]}}, {2, 1, Teacher{JwID: 1, NameCN: pair[1]}}}, nil)
		if err != nil || plan.Teachers[0].NameCN != pair[0] {
			t.Fatalf("collation %v: %+v %v", pair, plan, err)
		}
	}
}
