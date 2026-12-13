package importer

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestScheduleWriteOrderAcrossSemestersAndEmptyBatches(t *testing.T) {
	path := academicFixture(t, `
INSERT INTO jw_ws_schedule_table_datum_result_scheduleList
 (store_id,semester_id,lessonId,scheduleGroupId,weekday,teacherId) VALUES
 (80,407,'0100',702,3,45),(60,407,100,702,2,46),(10,399,99,703,4,47);
`)
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	// Section order determines new calendar IDs, even when semester and store
	// order differ. Preserve the gap for a batch that needs only stale deletes.
	order := make([]int64, 2*scheduleBatchSections+1)
	for i := range order {
		order[i] = int64(5000 + i)
	}
	order[0], order[1], order[len(order)-1] = 100, 101, 99
	scan := snapshot.ScheduleScan{SectionOrder: order, Terms: []int64{399, 401, 407}}
	var batches, weekdays []int64
	included := map[int64]bool{99: true, 100: true, 101: true}
	_, _, err = readSchedules(t.Context(), source, included, scan, func(index int64, rows []ScheduleBuild) error {
		batches = append(batches, index)
		for _, row := range rows {
			weekdays = append(weekdays, row.Weekday)
		}
		return nil
	})
	if err != nil || !slices.Equal(batches, []int64{0, 2}) || !slices.Equal(weekdays, []int64{2, 3, 1, 4}) {
		t.Fatalf("batches %v, slot order %v: %v", batches, weekdays, err)
	}
	_, pairs, err := LoadSchedules(t.Context(), source, included)
	want := []SectionTeacherPair{{99, 47}, {100, 46}, {100, 45}, {101, 301}}
	if err != nil || !slices.Equal(pairs, want) {
		t.Fatalf("section-teacher identities %+v, want %+v: %v", pairs, want, err)
	}
}

func TestScheduleKeyAndDates(t *testing.T) {
	zero, empty := int64(0), ""
	withRoom := scheduleKey(1, 2, "2026-01-03", 6, 750, 835, nil, 1, &zero)
	withoutRoom := scheduleKey(1, 2, "2026-01-03", 6, 750, 835, nil, 1, nil)
	if withRoom == withoutRoom || withoutRoom != scheduleKey(1, 2, "2026-01-03", 6, 750, 835, &empty, 1, nil) {
		t.Fatal("missing rooms and empty place names have different identity rules")
	}
	for _, input := range []string{"2026-01-03", "2026-01-03 00:00:00", "2026-01-03T08:00:00+08:00"} {
		slot := MapSchedule(snapshot.Row{"date": input}, nil, nil)
		if slot.Date == nil || slot.Date.Format("2006-01-02T15:04:05Z07:00") != "2026-01-03T00:00:00Z" || slot.DateText != input {
			t.Fatalf("lost source date or UTC instant for %q", input)
		}
	}
}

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

// A room belongs to the first child for the same semester and parent.
// Keep the original schedule/assignment order, including sparse old archives.
func TestScheduleStream(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rooms string
		want  []int64
	}{
		{"nested", `
CREATE TABLE jw_ws_schedule_table_datum_result_scheduleList_room(store_id,semester_id,parent_store_id,id);
INSERT INTO jw_ws_schedule_table_datum_result_scheduleList_room VALUES
 (70,'02',30,7),(60,2,30,6),(42,10,30,9),(20,'0',20,4),(10,2,12,NULL),(99,2,12,99);
`, []int64{4, 5, 6, 8}},
		{"legacy", `
CREATE TABLE jw_ws_schedule_table_datum_result_scheduleList_room(store_id,semester_id,parent_store_id);
INSERT INTO jw_ws_schedule_table_datum_result_scheduleList_room VALUES(60,2,30);
`, []int64{3, 5, 7, 8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "schedules.sqlite")
			raw, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			_, err = raw.Exec(`
CREATE TABLE jw_ws_schedule_table_datum_result_lessonList(store_id,id);
INSERT INTO jw_ws_schedule_table_datum_result_lessonList VALUES(1,100),(2,200);
CREATE TABLE jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList(parent_store_id,name,personId,teacherId);
INSERT INTO jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList VALUES(1,'indirect',80,42),(1,'no slots',81,43),(2,'excluded',82,44),(2,'missing but excluded',83,NULL),(1,'',84,NULL);
CREATE TABLE jw_ws_schedule_table_datum_result_scheduleList(store_id,semester_id,lessonId,scheduleGroupId,roomId,weekday,teacherId,personId);
INSERT INTO jw_ws_schedule_table_datum_result_scheduleList VALUES
 (41,'10',100,9,8,4,NULL,NULL),
 (30,'2',100,9,7,3,NULL,80),
 (12,'02',100,9,5,2,33,NULL),
 (20,NULL,100,9,3,1,34,NULL),
 (91,10,200,9,11,5,44,NULL);
` + tc.rooms + `ALTER TABLE jw_ws_schedule_table_datum_result_scheduleList ADD COLUMN personName TEXT;`)
			if err != nil {
				t.Fatal(err)
			}
			source, err := snapshot.OpenDatabase(path)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			records, pairs, err := LoadSchedules(t.Context(), source, map[int64]bool{100: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != len(tc.want) {
				t.Fatalf("got %d records, want %d", len(records), len(tc.want))
			}
			for i, slot := range records {
				if slot.Weekday != int64(i+1) || slot.RoomJwID == nil || *slot.RoomJwID != tc.want[i] {
					t.Fatalf("slot %d: %+v", i, slot)
				}
			}
			wantPairs := []SectionTeacherPair{{100, 34}, {100, 33}, {100, 42}, {100, 43}}
			if !slices.Equal(pairs, wantPairs) {
				t.Fatalf("ordered pairs: %+v", pairs)
			}
			if _, _, err := LoadSchedules(t.Context(), source, map[int64]bool{200: true}); err == nil || err.Error() != "named assignment has no teacher identity" {
				t.Fatalf("missing teacher in included lesson: %v", err)
			}
			var selected []int64
			if err := source.EachScheduleIn(t.Context(), snapshot.ScheduleScan{Terms: []int64{2}}, func(row snapshot.Row) error {
				if _, found := row["personName"]; found {
					t.Fatal("copied unrelated teacher text in the slot projection")
				}
				selected = append(selected, row["store_id"].(int64))
				if tc.name == "nested" && row["store_id"] == int64(30) && row["nestedRoomId"] != int64(6) {
					t.Fatalf("incorrect room after term filter: %+v", row)
				}
				return nil
			}); err != nil || !slices.Equal(selected, []int64{12, 30}) {
				t.Fatalf("selected semester: %v %v", selected, err)
			}
			stop := errors.New("stop")
			if err := source.EachSchedule(t.Context(), func(snapshot.Row) error { return stop }); !errors.Is(err, stop) {
				t.Fatalf("callback error: %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := source.EachSchedule(ctx, func(snapshot.Row) error { return nil }); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled query: %v", err)
			}
		})
	}
}
