package snapshot

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

func TestScheduleTeacherProjection(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"full", `
CREATE TABLE ` + ScheduleTable + `(store_id INTEGER PRIMARY KEY,lessonId,teacherId,personName,semester_id,personId,unrelated);
INSERT INTO ` + ScheduleTable + ` VALUES
(40,1,2,'Earlier',3,4,'another slot'),
(10,1,2,'Earlier',3,4,'first slot'),
(20,1,2,'Alternate',3,4,'second slot'),
(30,1,2,'Earlier',3,5,'person change');
`},
		{"sparse", `
CREATE TABLE ` + ScheduleTable + `(legacy INTEGER PRIMARY KEY,personName,unrelated) WITHOUT ROWID;
INSERT INTO ` + ScheduleTable + ` VALUES (2,'Alternate',5),(1,'Earlier',6),(3,'Earlier',7);
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "teacher.sqlite")
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err = db.Exec(tc.sql); err != nil {
				t.Fatal(err)
			}
			source, err := OpenDatabase(path)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			var names []string
			if err = source.EachScheduleTeacher(t.Context(), func(row Row) error {
				if _, found := row["unrelated"]; found {
					t.Error("loaded unused slot data")
				}
				names = append(names, row["personName"].(string))
				if tc.name == "full" && len(names) == 3 && row["personId"] != int64(5) {
					t.Error("lost distinct person ID")
				}
				return nil
			}); err != nil || !slices.Equal(names, []string{"Earlier", "Alternate", "Earlier"}) {
				t.Fatalf("teacher projection %v, %v", names, err)
			}
		})
	}
}

func TestScheduleProjection(t *testing.T) {
	var slot ScheduleRow
	fields, dest := slot.projection([]string{"store_id", "personName", "lessonId", "roomId", "date", "semester_id", "startUnit"})
	if !slices.Equal(fields, []string{"slot.store_id", "slot.semester_id", "slot.lessonId", "slot.date", "slot.roomId"}) ||
		!slices.Equal(dest, []any{&slot.StoreID, &slot.Semester, &slot.LessonID, &slot.Date, &slot.RoomID}) {
		t.Fatalf("archive projection %v", fields)
	}
}

func TestScheduleValuesAndNulls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slots.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
CREATE TABLE ` + ScheduleTable + `(
  teacherId,personId,date,roomId,lessonId,semester_id,store_id,periods,weekday,
  customPlace,lessonType,weekIndex,scheduleGroupId,experiment,startTime,endTime,exerciseClass
);
INSERT INTO ` + ScheduleTable + ` VALUES
  (81,92,'2026-12-12',17,42,'003',50,1.5,6,'东区','实验',9,111,'part',750,925,0),
  (NULL,NULL,NULL,NULL,42,3,51,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL);
CREATE TABLE ` + scheduleRooms + `(store_id,semester_id,parent_store_id,id);
INSERT INTO ` + scheduleRooms + ` VALUES(11,3,50,27);
`)
	if err != nil {
		t.Fatal(err)
	}
	source, err := OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	var got []ScheduleRow
	err = source.EachScheduleIn(t.Context(), ScheduleScan{SectionOrder: []int64{5, 42}}, func(row *ScheduleRow) error {
		got = append(got, *row)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []ScheduleRow{{
		StoreID: int64(50), Semester: "003", LessonID: int64(42), GroupID: int64(111), Periods: 1.5, Date: "2026-12-12", Weekday: int64(6),
		StartTime: int64(750), EndTime: int64(925), TeacherID: int64(81), PersonID: int64(92), Experiment: "part", CustomPlace: "东区",
		LessonType: "实验", WeekIndex: int64(9), ExerciseClass: int64(0), RoomID: int64(17), NestedRoomID: int64(27), SectionOrdinal: int64(1),
	}, {
		StoreID: int64(51), Semester: int64(3), LessonID: int64(42), SectionOrdinal: int64(1),
	}}
	if !slices.Equal(got, want) {
		t.Fatalf("slot projection %+v, want %+v", got, want)
	}
}
