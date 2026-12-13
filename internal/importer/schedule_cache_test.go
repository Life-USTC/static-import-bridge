package importer

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

// Keep the second semester on separate SQLite pages without changing section
// scope. Each original logical slot has a distinct week index.
const twoTermSlots = `
INSERT INTO catalog_teach_semester_list VALUES(402,'202502','Next semester');
INSERT INTO catalog_teach_lesson_list_for_teach VALUES(102,12,402,'FIXTURE.02',2,32);
INSERT INTO catalog_teach_lesson_list_for_teach_course VALUES(12,201,'FIXTURE','Fixture course');
INSERT INTO jw_ws_schedule_table_datum_result_lessonList VALUES(102,22,402,27,32,20,30);
INSERT INTO jw_ws_schedule_table_datum_result_scheduleGroupList VALUES(702,102,1,30,20,32,1);
WITH RECURSIVE seq(n) AS (VALUES(2) UNION ALL SELECT n+1 FROM seq WHERE n<200)
INSERT INTO jw_ws_schedule_table_datum_result_scheduleList
 SELECT 40+n,401,101,701,301,301,'Fixture teacher','2025-09-01',1,750,925,n,2 FROM seq;
INSERT INTO jw_ws_schedule_table_datum_result_scheduleList VALUES
 (241,402,102,702,301,301,'Fixture teacher','2026-01-03',2,750,925,1,3);
INSERT INTO upstream_fetches VALUES(5,'catalog_teach_lesson_list_for_teach','semester_id=402',1),
 (6,'catalog_teach_exam_list','semester_id=402',1),
 (7,'jw_ws_schedule_table_datum','semester_id=402&chunk_index=0',1);`

func TestScheduleOnlyImportPlan(t *testing.T) {
	path := academicFixture(t, twoTermSlots)
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	var available bool
	if err = db.QueryRow("SELECT sqlite_compileoption_used('ENABLE_DBSTAT_VTAB')").Scan(&available); err != nil {
		t.Fatal(err)
	}
	var last *academicReference
	for _, edit := range []string{"", "UPDATE " + snapshot.ScheduleTable + " SET periods=5 WHERE store_id=41", "UPDATE " + snapshot.ScheduleTable + " SET teacherId=302,personId=302, personName='Different teacher' WHERE store_id=41", "UPDATE " + snapshot.ScheduleTable + " SET semester_id=401 WHERE store_id=241"} {
		if _, err := db.Exec(edit); err != nil {
			t.Fatal(err)
		}
		src, err := snapshot.OpenDatabase(path)
		if err != nil {
			t.Fatal(err)
		}
		meta, err := src.Metadata(ctx)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := ValidateCompleteness(ctx, src, meta)
		if err != nil {
			t.Fatal(err)
		}
		inputs := src.AcademicFingerprints(ctx)
		p, err := planAcademicInputs(ctx, src, scope, inputs, last)
		full, fullErr := buildAcademicPlan(ctx, src, scope)
		src.Close()
		if strings.Contains(edit, "semester_id=401") {
			if err == nil || fullErr == nil {
				t.Fatal("cross-semester slot accepted")
			}
			break
		}
		if err != nil || fullErr != nil {
			t.Fatalf("reused=%v full=%v", err, fullErr)
		}
		if !maps.Equal(p.Digests, full.Digests) || p.ScheduleCount != 201 || p.ScheduleCount != full.ScheduleCount {
			t.Fatal("single-semester remap diverged")
		}
		if (available && edit != "") != p.skippedSemesters["semester:402"] || p.skippedSemesters["semester:401"] {
			t.Fatalf("wrong history coverage: %v", p.skippedSemesters)
		}
		if p.needsHistory(map[string]bool{"semester:402": true}) != p.skippedSemesters["semester:402"] {
			t.Fatal("unexpected stale-group decision")
		}
		last = referenceFor(inputs, scope, p, p.counts(youngPlan{}))
	}
}

func TestPostgresChangedHistoricalReceiptForcesFullPlan(t *testing.T) {
	tx := restrictedFixture(t)
	if err := Record(tx, "global", Generation{time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), strings.Repeat("c", 64), 9}, nil); err != nil {
		t.Fatal(err)
	}
	path := academicFixture(t, twoTermSlots)
	cache := &AcademicCache{}
	run := func() {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(raw)
		report, err := RunImport(t.Context(), tx, ImportConfig{Path: path, SHA256: hex.EncodeToString(hash[:]), Reuse: cache})
		if err != nil || report.Outcome != "committed" || report.PlannedRecordCounts["schedules"] != 201 {
			t.Fatalf("unexpected import: %v, %v", report, err)
		}
	}
	run()
	var slot Schedule
	if err := tx.Where("periods = ?", 3).Take(&slot).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&slot).Update("periods", 9).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Model(&State{}).Where("id=?", "semester:402").Update("snapshotSha256", strings.Repeat("a", 64)).Error; err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("UPDATE metadata SET value='2026-01-01T00:01:00Z' WHERE key='generated_at'; UPDATE " + snapshot.ScheduleTable + " SET periods=5 WHERE store_id=41"); err != nil {
		t.Fatal(err)
	}
	run()
	var reloaded Schedule
	if err := tx.Where("id=?", slot.ID).Take(&reloaded).Error; err != nil || reloaded.Periods != 3 {
		t.Fatalf("stale historical schedule: %v %v", reloaded, err)
	}
	var links int64
	if err := tx.Model(&ScheduleTeacher{}).Where(`"A"=?`, slot.ID).Count(&links).Error; err != nil || links != 1 {
		t.Fatalf("lost historical participant: %d %v", links, err)
	}
}

func TestScheduleSummaryRequiresStableCatalogLinks(t *testing.T) {
	previous := &academicPlan{Digests: map[string]string{"semester:1": "a", "semester:2": "b"}, TeacherPairs: []SectionTeacherPair{{1, 123}}}
	previous.prepareSchedules(map[int64]string{1: "old", 2: "unmodified"})
	previous.slots.counts = map[int64]int{1: 21, 2: 30}
	terms := map[int64]*termDigest{1: {}, 2: {}}
	for _, tc := range []struct {
		name        string
		id          int64
		secondCount int
		reuse       bool
	}{
		{"stable", 123, 30, true},
		{"reassigned", 456, 30, false},
		{"missing count", 123, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := &academicPlan{Digests: map[string]string{}, TeacherPairs: []SectionTeacherPair{{1, tc.id}}}
			current.prepareSchedules(map[int64]string{1: "new", 2: "unmodified"})
			previous.slots.counts[2] = tc.secondCount
			changed := current.changedScheduleTerms(terms, &academicReference{plan: *previous})
			if tc.reuse {
				if len(changed) != 1 || changed[0] != 1 || current.ScheduleCount != 30 || current.Digests["semester:2"] != "b" {
					t.Fatalf("incorrectly reused %v", changed)
				}
			} else if changed != nil || current.ScheduleCount != 0 || len(current.Digests) != 0 {
				t.Fatal("incomplete or mismatched history reused")
			}
		})
	}
}
