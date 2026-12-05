package importer

import (
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"testing"
)

func TestExamMetadataMapping(t *testing.T) {
	row := snapshot.Row{"id": int64(3), "examDate": "2026-12-03", "adminclasseNames": "Class A", "startTime": "0900"}
	lesson := snapshot.Row{"id": int64(1)}
	build, err := MapExam(row, lesson, nil, []snapshot.Row{{"room": " Room ", "count": "20"}, {"room": " "}}, []snapshot.Row{{"id": int64(7), "cn": " 监考人 "}})
	if err != nil || build == nil {
		t.Fatal(err)
	}
	if build.StartTime == nil || *build.StartTime != 900 || build.AdminClassNames == nil || *build.AdminClassNames != "Class A" || len(build.Rooms) != 1 || build.Rooms[0].Count != 20 || build.Monitors[0].NameEN != nil || build.ExamDate == nil {
		t.Fatalf("exam %+v", build)
	}
	if _, err = MapExam(row, lesson, nil, nil, []snapshot.Row{{"cn": "No ID"}}); err == nil {
		t.Fatal("monitor without identity accepted")
	}
}
