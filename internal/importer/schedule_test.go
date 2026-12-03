package importer

import (
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"testing"
)

func TestScheduleMergeAndParticipantConflicts(t *testing.T) {
	row := snapshot.Row{"lessonId": int64(1), "scheduleGroupId": int64(2), "date": "2026-12-03", "weekday": int64(4), "startTime": int64(750), "endTime": int64(925), "weekIndex": int64(1), "periods": 1.5, "exerciseClass": int64(0)}
	a, b := int64(10), int64(20)
	merged := MapSchedule(row, &a, nil)
	row["periods"] = 2.5
	row["exerciseClass"] = int64(1)
	if err := MergeSchedule(&merged, MapSchedule(row, &b, nil)); err != nil {
		t.Fatal(err)
	}
	if merged.Periods != 2.5 || merged.ExerciseClass != nil || !merged.ExerciseConflict || len(merged.Teachers) != 2 || merged.StartUnit != 1 || merged.EndUnit != 2 {
		t.Fatalf("%+v", merged)
	}
	if err := MergeSchedule(&merged, MapSchedule(row, &a, nil)); err == nil {
		t.Fatal("conflicting teacher periods accepted")
	}
	row["periods"] = 1.5
	row["exerciseClass"] = int64(0)
	row["lessonType"] = "type"
	if err := MergeSchedule(&merged, MapSchedule(row, nil, nil)); err != nil {
		t.Fatal(err)
	}
	row["lessonType"] = "conflict"
	if err := MergeSchedule(&merged, MapSchedule(row, nil, nil)); err == nil {
		t.Fatal("conflicting lesson type accepted")
	}
	if a, b := scheduleUnits(800, 900); a != 0 || b != 0 {
		t.Fatal("unrecognized times inferred as periods")
	}
}
