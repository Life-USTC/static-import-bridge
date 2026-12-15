package importer

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestPostgresScheduleParticipationSourceReplay(t *testing.T) {
	tx := restrictedFixture(t)
	cache := &AcademicCache{}
	const fixture = `
ALTER TABLE %[1]s ADD COLUMN exerciseClass;
ALTER TABLE %[1]s ADD COLUMN roomId;
DELETE FROM %[1]s;
INSERT INTO %[1]s VALUES
  (%[3]d,401,101,701,301,301,'Fixture teacher','2025-09-01',1,750,925,1,2.5,0,401),
  (%[4]d,401,101,701,302,302,'Fixture teacher','2025-09-01',1,750,925,1,4,1,401),
  (%[5]d,401,101,701,303,303,'Fixture teacher','2025-09-01',1,750,925,1,NULL,%[6]s,401);
UPDATE metadata SET value='%[2]s' WHERE key='generated_at';`
	type fact struct {
		Teacher       int64
		Name          string
		Periods       sql.NullFloat64
		ExerciseClass sql.NullBool
	}
	want := []fact{
		{301, "Fixture teacher", sql.NullFloat64{Float64: 2.5, Valid: true}, sql.NullBool{Valid: true}},
		{302, "Fixture teacher", sql.NullFloat64{Float64: 4, Valid: true}, sql.NullBool{Bool: true, Valid: true}},
		{303, "Fixture teacher", sql.NullFloat64{}, sql.NullBool{}},
	}
	var meetingID int64
	for i, trial := range []struct {
		name     string
		storeIDs [3]int
		flag     string
	}{
		{"first", [3]int{41, 42, 43}, "NULL"},
		{"reversed", [3]int{43, 42, 41}, "NULL"},
		{"rotated", [3]int{42, 43, 41}, "NULL"},
		{"corrected flag", [3]int{42, 43, 41}, "0"},
	} {
		if !t.Run(trial.name, func(t *testing.T) {
			// SQLite visits store IDs in order, so assigning new IDs changes the
			// merge order even though the INSERT order is fixed.
			stamp := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)
			path := academicFixture(t, fmt.Sprintf(fixture, snapshot.ScheduleTable, stamp,
				trial.storeIDs[0], trial.storeIDs[1], trial.storeIDs[2], trial.flag))
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256(raw)
			report, err := RunImport(t.Context(), tx, ImportConfig{Path: path, SHA256: hex.EncodeToString(hash[:]), Reuse: cache})
			if err != nil || report.Outcome != "committed" || report.PlannedRecordCounts["schedules"] != 1 {
				t.Fatalf("wanted one imported meeting, got %+v, %v", report, err)
			}

			var meetings []Schedule
			if err := tx.Where(`"sectionId" = (SELECT id FROM "Section" WHERE "jwId" = 101)`).Find(&meetings).Error; err != nil {
				t.Fatal(err)
			}
			if len(meetings) != 1 || meetings[0].ID == 0 || meetings[0].Periods != 4 || meetings[0].ExerciseClass != nil {
				t.Fatalf("wanted one meeting with four periods and a mixed exercise class, got %+v", meetings)
			}
			if meetingID == 0 {
				meetingID = meetings[0].ID
			} else if meetings[0].ID != meetingID {
				t.Fatalf("meeting ID changed from %d to %d", meetingID, meetings[0].ID)
			}

			var facts []fact
			if err := tx.Raw(`
SELECT teacher."jwId" AS teacher, teacher."nameCn" AS name, link.periods,
       link."exerciseClass" AS exercise_class
FROM "_ScheduleTeachers" link JOIN "Teacher" teacher ON teacher.id = link."B"
WHERE link."A" = ? ORDER BY teacher."jwId"`, meetingID).Scan(&facts).Error; err != nil {
				t.Fatal(err)
			}
			if trial.flag == "0" {
				want[2].ExerciseClass = sql.NullBool{Valid: true}
			}
			if !slices.Equal(facts, want) {
				t.Fatalf("teacher facts = %+v, want %+v", facts, want)
			}
		}) {
			return
		}
	}
}
