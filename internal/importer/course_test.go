package importer

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestLatestCourseIdentityAndTieBreak(t *testing.T) {
	name := "Old english"
	base := CourseBuild{JwID: 1, Code: "C1", NameCN: "旧名", NameEN: &name}
	newest := base
	newest.NameCN = "新名"
	newest.NameEN = nil
	other := CourseBuild{JwID: 2, Code: "C2", NameCN: base.NameCN}
	selected, err := SelectLatestCourses([]CourseOccurrence{{202401, base}, {202401, other}})
	if err != nil || len(selected) != 2 || selected[0].JwID == selected[1].JwID {
		t.Fatalf("distinct identities with the same display name: %+v, %v", selected, err)
	}
	for _, items := range [][]CourseOccurrence{{{202401, base}, {202501, newest}}, {{202501, newest}, {202401, base}}} {
		selected, err = SelectLatestCourses(items)
		if err != nil || len(selected) != 1 || selected[0].NameCN != "新名" || selected[0].NameEN != nil {
			t.Fatalf("%+v %v", selected, err)
		}
	}
	// JavaScript compares UTF-16; supplementary characters precede U+E000.
	low, high := base, base
	low.NameCN = "😀"
	high.NameCN = "\ue000"
	for _, items := range [][]CourseOccurrence{{{1, low}, {1, high}}, {{1, high}, {1, low}}} {
		selected, err = SelectLatestCourses(items)
		if err != nil || selected[0].NameCN != high.NameCN {
			t.Fatal("metadata tie break differs from JavaScript")
		}
	}
	for _, other := range []CourseBuild{{JwID: 2, Code: "C1", NameCN: "other"}, {JwID: 1, Code: "C2", NameCN: "other"}} {
		if _, err = SelectLatestCourses([]CourseOccurrence{{1, base}, {2, other}}); err == nil {
			t.Fatal("conflicting identity accepted")
		}
	}
}
func TestCourseSQLiteMapping(t *testing.T) {
	path := filepath.Join(t.TempDir(), "course.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "catalog_teach_lesson_list_for_teach"
	for _, suffix := range []string{"course", "courseCategory", "classType", "courseClassify", "education", "courseGradation", "courseType"} {
		if _, err = raw.Exec(`CREATE TABLE ` + prefix + `_` + suffix + `(parent_store_id,id,cn,en,code)`); err != nil {
			t.Fatal(err)
		}
	}
	_, err = raw.Exec(`CREATE TABLE catalog_teach_lesson_list_for_teach(store_id,semester_id);
 INSERT INTO catalog_teach_lesson_list_for_teach VALUES(10,202401),(20,202501);
 INSERT INTO catalog_teach_lesson_list_for_teach_course VALUES(10,5,'旧名','old','C1'),(20,5,'新名',NULL,'C1');
 INSERT INTO catalog_teach_lesson_list_for_teach_courseType VALUES(20,NULL,' 必修 ',NULL,NULL);`)
	if err != nil {
		t.Fatal(err)
	}
	raw.Close()
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	courses, parents, err := LoadCourses(t.Context(), source)
	if err != nil || len(courses) != 1 || courses[0].NameCN != "新名" || courses[0].Type == nil || *courses[0].Type != "必修" || parents[10] != 5 || parents[20] != 5 {
		t.Fatalf("%+v %+v %v", courses, parents, err)
	}
}
