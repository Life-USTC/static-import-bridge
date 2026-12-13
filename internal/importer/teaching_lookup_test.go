package importer

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestTeachingLookupSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "teaching.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
 CREATE TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_title(id,nameZh,nameEn,code,enabled);
 INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_title VALUES(1,'职称','Title','T',0),(1,'后来记录',NULL,'T2',1),(2,'缺少代码',NULL,NULL,1);
 CREATE TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_teacherLessonType(id,nameZh,nameEn,code,role,enabled);
 INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_teacherLessonType VALUES(3,'授课',NULL,'L','主讲','false');
 CREATE TABLE catalog_teach_exam_list_examBatch(id,name,semester_id);
 INSERT INTO catalog_teach_exam_list_examBatch VALUES(4,'旧批次',202401),(4,'新批次',202501),(5,'其他批次',202401);
 `)
	if err != nil {
		t.Fatal(err)
	}
	raw.Close()
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	result, err := LoadTeachingLookups(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Titles) != 1 || result.Titles[0].NameCN != "职称" || result.Titles[0].Enabled == nil || *result.Titles[0].Enabled {
		t.Fatalf("titles %+v", result.Titles)
	}
	if len(result.LessonTypes) != 1 || result.LessonTypes[0].Role == nil || *result.LessonTypes[0].Role != "主讲" || result.LessonTypes[0].Enabled == nil || *result.LessonTypes[0].Enabled {
		t.Fatalf("types %+v", result.LessonTypes)
	}
	if len(result.ExamBatches) != 2 || result.ExamBatches[0].JwID != 4 || result.ExamBatches[0].NameCN != "新批次" {
		t.Fatalf("batches %+v", result.ExamBatches)
	}
	if _, err = SelectLatestExamBatches([]ExamBatchOccurrence{{1, ExamBatch{JwID: 4, NameCN: "a"}}, {1, ExamBatch{JwID: 4, NameCN: "b"}}}); err == nil {
		t.Fatal("conflicting exam batches accepted")
	}
}
