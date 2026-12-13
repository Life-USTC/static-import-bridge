package importer

import (
	"slices"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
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

func TestExamRoomIdentity(t *testing.T) {
	rooms := []snapshot.Row{
		{"room": " 3A102 ", "count": "8"},
		{"room": "3A102", "count": int64(8)},
		{"room": "3A102", "count": int64(5)},
		{"room": "3A104", "count": int64(8)},
		{"room": "3A104"},
		{"room": "3A104", "count": nil},
		{"room": "3A104", "count": int64(0)},
	}
	got, err := MapExam(snapshot.Row{"id": int64(13909)}, snapshot.Row{"id": int64(101)}, nil, rooms, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A missing count and an explicit zero have different source identities.
	want := []ExamRoom{
		{Room: "3A102", Count: 8},
		{Room: "3A102", Count: 5},
		{Room: "3A104", Count: 8},
		{Room: "3A104", Count: 0},
		{Room: "3A104", Count: 0},
	}
	if got == nil || !slices.Equal(got.Rooms, want) {
		t.Fatalf("unexpected room order or identity: %+v", got)
	}
}
