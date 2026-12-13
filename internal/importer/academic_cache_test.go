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

func TestCommittedReferenceIsBounded(t *testing.T) {
	p := fixturePlan(t, "")
	p.Profiles = CatalogProfiles{Courses: []OfficialProfile{{CourseBuild: CourseBuild{JwID: 9, Code: "C"}, document: "must not survive"}}}
	scope := Completeness{CatalogMinSemester: 401}
	h := snapshot.Fingerprints{"table": "h"}
	ref := referenceFor(h, scope, p, p.counts(youngPlan{}))
	var c AcademicCache
	c.previous.Store(ref)
	loaded, counts := c.load(h, scope)
	if counts["sections"] != 1 || counts["schedules"] != 1 || loaded.Profiles.Courses[0].document != "" || loaded.Sections != nil || loaded.TeacherPairs != nil || loaded.Groups != nil {
		t.Fatal("cached historical rows or lost complete record counts")
	}
	counts["sections"] = 50
	if _, again := c.load(h, scope); again["sections"] != 1 {
		t.Fatal("caller modified cached counts")
	}
	for _, key := range []snapshot.Fingerprints{nil, {"table": "other"}} {
		if loaded, _ := c.load(key, scope); loaded != nil {
			t.Error("accepted an unverified source")
		}
	}
	if other, _ := c.load(h, Completeness{CatalogMinSemester: 402}); other != nil {
		t.Fatal("accepted a different completeness scope")
	}
}

func TestPostgresReferenceCacheChecksRecordedGroups(t *testing.T) {
	tx := restrictedFixture(t)
	if err := Record(tx, "global", Generation{time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), strings.Repeat("4", 64), 9}, nil); err != nil {
		t.Fatal(err)
	}
	related, err := os.ReadFile("../../tests/fixtures/catalog-related-snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	// The academic fixture already owns the metadata table.
	_, extra, ok := strings.Cut(string(related), ";")
	if !ok {
		t.Fatal("incomplete related catalog fixture")
	}
	path := academicFixture(t, referenceProfileFixture+extra)
	cache := &AcademicCache{}
	run := func() {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(raw)
		r, err := RunImport(t.Context(), tx, ImportConfig{Path: path, SHA256: hex.EncodeToString(digest[:]), Reuse: cache})
		if err != nil || r.Outcome != "committed" || r.PlannedRecordCounts["sections"] != 1 {
			t.Fatalf("generation: %v %v", r, err)
		}
		stats := r.Reconciliation.OfficialRelationships
		if stats == nil || stats.StudyPlans == nil || *stats.StudyPlans != 1 || stats.PublicModules == nil || *stats.PublicModules != 1 {
			t.Fatalf("changed study plan counts: %+v", stats)
		}
		*stats.StudyPlans = 900 // Reports must never alias the committed receipt.
	}
	run()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var supported bool
	if err = db.QueryRow("SELECT sqlite_compileoption_used('ENABLE_DBSTAT_VTAB')").Scan(&supported); err != nil {
		t.Fatal(err)
	}
	previous := cache.previous.Load()
	if supported != (previous != nil) {
		t.Error("unexpected reference cache availability")
	}
	if supported && (previous == nil || previous.programs == nil || previous.programs.studyPlans != 1) {
		t.Fatal("missing committed program receipt")
	}
	if _, err = db.Exec("UPDATE metadata SET value='2026-01-01T00:01:00Z' WHERE key='generated_at'"); err != nil {
		t.Fatal(err)
	}
	run()
	if previous != cache.previous.Load() {
		t.Error("metadata-only generation unnecessarily replaced its reference")
	}
	// Another importer replaced the table under the same database connection.
	if err = tx.Model(&Section{}).Where(`"jwId"=?`, 101).Update("stdCount", 47).Error; err != nil {
		t.Fatal(err)
	}
	if err = tx.Model(&State{}).Where(`id=?`, "semester:401").Update("snapshotSha256", strings.Repeat("e", 64)).Error; err != nil {
		t.Fatal(err)
	}
	if err = tx.Model(&CatalogState{}).Where("source=?", "program").Update("digest", strings.Repeat("f", 64)).Error; err != nil {
		t.Fatal(err)
	}
	if err = tx.Where("source=?", "program").Delete(&CatalogRecord{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE metadata SET value='2026-01-01T00:02:00Z' WHERE key='generated_at'"); err != nil {
		t.Fatal(err)
	}
	run()
	var stored Section
	if err = tx.Where(`"jwId"=?`, 101).Take(&stored).Error; err != nil || *stored.StdCount != 20 {
		t.Fatalf("reference did not rebuild newer database generation: %v", err)
	}
	var rows int64
	if err = tx.Model(&CatalogRecord{}).Where("source=?", "program").Count(&rows).Error; err != nil || rows != 3 {
		t.Fatalf("changed database receipt did not restore program rows: %d %v", rows, err)
	}

	// The next generation edits a section only. A conflicting profile receipt in
	// PostgreSQL must still restore official documents from the same source.
	if err = tx.Model(&State{}).Where("id=?", officialProfilesGroup).Update("snapshotSha256", strings.Repeat("f", 64)).Error; err != nil {
		t.Fatal(err)
	}
	if err = tx.Model(&Course{}).Where(`"jwId"=?`, 201).Update("officialProfile", nil).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE metadata SET value='2026-01-01T00:03:00Z' WHERE key='generated_at';UPDATE jw_ws_schedule_table_datum_result_lessonList SET stdCount=29"); err != nil {
		t.Fatal(err)
	}
	run()
	var count int64
	if err = tx.Model(&Course{}).Where(`"jwId"=? AND "officialProfile" IS NOT NULL`, 201).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("profile receipt repair: %d %v", count, err)
	}
}

func TestProgramReuseRequiresVerifiedTablesAndCounts(t *testing.T) {
	source, metadata := relatedFixture(t, "")
	inputs := snapshot.Fingerprints{programTree: "t", programPlans: "p", programModules: "m", programMemberships: "c"}
	last := &academicReference{inputs: inputs, programs: &programReceipt{digest: "verified", studyPlans: 1, publicModules: 1}}
	for table := range inputs {
		changed := maps.Clone(inputs)
		changed[table] = "changed"
		if last.programsFor(changed) != nil {
			t.Fatalf("accepted a change to %s", table)
		}
		delete(changed, table)
		if last.programsFor(changed) != nil {
			t.Fatalf("accepted missing %s", table)
		}
	}
	if last.programsFor(nil) != nil {
		t.Fatal("accepted unsupported SQLite fingerprints")
	}
	previous := last.programsFor(inputs)
	catalog, err := loadRelatedCatalog(t.Context(), source, metadata, previous)
	if err != nil || catalog.previousPrograms != last.programs || catalog.Programs != nil {
		t.Fatalf("unchanged catalog parsed again: %v", err)
	}
	metadata[programPlans+"_count"] = "13"
	if _, err = loadRelatedCatalog(t.Context(), source, metadata, previous); err == nil {
		t.Fatal("accepted a mismatched plan count")
	}
	delete(metadata, programPlans+"_count")
	catalog, err = loadRelatedCatalog(t.Context(), source, metadata, previous)
	if err != nil || catalog.Programs != nil || catalog.previousPrograms != nil {
		t.Fatalf("used a source without a declared count: %v", err)
	}
}

const referenceProfileFixture = `
CREATE TABLE catalog_teach_course_infos (id, code, payload_json);
INSERT INTO catalog_teach_course_infos VALUES (201,'FIXTURE','{"id":201,"code":"FIXTURE","description":"retained"}');
CREATE TABLE catalog_teach_lesson_infos(id, code, semester_id, courseId, payload_json);
INSERT INTO catalog_teach_lesson_infos VALUES(101,'FIXTURE.01',401,201,'{"id":101,"code":"FIXTURE.01","courseId":201}');
`

func TestProfileSummaryRequiresMatchingInputs(t *testing.T) {
	inputs := snapshot.Fingerprints{"catalog_teach_course_infos": "a", "catalog_teach_lesson_infos": "b", "lessons": "c"}
	load := func(edit string, inputs snapshot.Fingerprints, last *academicReference) *academicPlan {
		t.Helper()
		src, err := snapshot.OpenDatabase(academicFixture(t, referenceProfileFixture+edit))
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		meta, err := src.Metadata(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		scope, err := ValidateCompleteness(t.Context(), src, meta)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := planAcademicInputs(t.Context(), src, scope, inputs, last)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	base := load("", inputs, nil)
	last := referenceFor(inputs, Completeness{}, base, base.counts(youngPlan{}))
	for _, tc := range []struct {
		name, edit string
		reuse      bool
	}{
		{"schedule", "UPDATE jw_ws_schedule_table_datum_result_scheduleList SET periods=12", true},
		{"enrollment", "UPDATE jw_ws_schedule_table_datum_result_lessonList SET stdCount=47", true},
		{"section identity", "UPDATE catalog_teach_lesson_list_for_teach SET code='FIXTURE.02'", false},
		{"course reference", "UPDATE catalog_teach_lesson_list_for_teach_course SET cn='Other'", false},
		{"profile", "UPDATE catalog_teach_course_infos SET payload_json='{\"id\":201,\"code\":\"FIXTURE\",\"description\":\"edited\"}'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := maps.Clone(inputs)
			keys["lessons"] = "different"
			if tc.name == "profile" {
				keys["catalog_teach_course_infos"] = "different"
			}
			cached := load(tc.edit, keys, last)
			full := load(tc.edit, nil, nil)
			if cached.reusedProfiles != tc.reuse || !maps.Equal(cached.Digests, full.Digests) || !maps.Equal(cached.counts(youngPlan{}), full.counts(youngPlan{})) {
				t.Fatalf("reused=%v, cached and uncached plans disagree", cached.reusedProfiles)
			}
			if tc.reuse && (len(cached.Profiles.Sections) != 0 || cached.Profiles.Courses[0].document != "") {
				t.Fatal("profile payload retained")
			}
		})
	}
}

func TestScheduleReuseValidatesOtherInputs(t *testing.T) {
	scope := Completeness{CatalogMinSemester: 401}
	prior := snapshot.Fingerprints{snapshot.ScheduleTable: "slots", "other": "before"}
	last := &academicReference{inputs: prior, scope: scope}
	changed := maps.Clone(prior)
	changed[snapshot.ScheduleTable] = "changed"
	if !last.onlySchedules(changed, scope) || last.onlySchedules(nil, scope) || last.onlySchedules(changed, Completeness{}) {
		t.Fatal("unverified schedule reuse")
	}
	changed["other"] = "after"
	if last.onlySchedules(changed, scope) {
		t.Fatal("non-schedule change missed")
	}
	delete(changed, "other")
	if last.onlySchedules(changed, scope) {
		t.Fatal("removed table missed")
	}
	if len(prior) != 2 || len(changed) != 1 {
		t.Fatal("fingerprints mutated")
	}
}
