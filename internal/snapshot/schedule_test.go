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
