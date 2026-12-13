package importer

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestSnapshotCompletenessSafety(t *testing.T) {
	for _, tc := range []struct {
		name, mutation string
		metadata       map[string]string
		valid          bool
	}{
		{name: "complete", valid: true},
		{name: "encoded context", mutation: `UPDATE upstream_fetches SET context='semester%5Fid=%34%30%31&chunk_index=0' WHERE source='jw_ws_schedule_table_datum'`, valid: true},
		{name: "invalid first context value", mutation: `UPDATE upstream_fetches SET context='semester_id=%gg&semester_id=401&chunk_index=0' WHERE source='jw_ws_schedule_table_datum'`},
		{name: "semicolon first context value", mutation: `UPDATE upstream_fetches SET context='semester_id=401;ignored&semester_id=401&chunk_index=0' WHERE source='jw_ws_schedule_table_datum'`},
		{name: "missing chunk", mutation: `DELETE FROM upstream_fetches WHERE source='jw_ws_schedule_table_datum'`},
		{name: "duplicate chunk", mutation: `INSERT INTO upstream_fetches SELECT 9,source,context,ok FROM upstream_fetches WHERE source='jw_ws_schedule_table_datum'`},
		{name: "undeclared failure", mutation: `UPDATE upstream_fetches SET ok=0 WHERE source='catalog_teach_exam_list'`},
		{name: "declared unavailable exams", mutation: `UPDATE upstream_fetches SET ok=0 WHERE source='catalog_teach_exam_list'`, metadata: map[string]string{"catalog_exam_unavailable_semester_ids": "401"}, valid: true},
		{name: "contradictory exam success", metadata: map[string]string{"catalog_exam_unavailable_semester_ids": "401"}},
		{name: "partial curriculum", metadata: map[string]string{"curriculum_unavailable_semester_ids": "401"}},
		{name: "safe unavailable curriculum", mutation: `DELETE FROM catalog_teach_lesson_list_for_teach; DELETE FROM upstream_fetches WHERE source IN ('catalog_teach_lesson_list_for_teach','jw_ws_schedule_table_datum'); INSERT INTO upstream_fetches VALUES(9,'catalog_teach_lesson_list_for_teach','semester_id=401',0)`, metadata: map[string]string{"curriculum_unavailable_semester_ids": "401"}, valid: true},
		{name: "duplicate section", mutation: `INSERT INTO catalog_teach_lesson_list_for_teach SELECT * FROM catalog_teach_lesson_list_for_teach`},
		{name: "contradictory expected count", metadata: map[string]string{"jw_schedule_expected_chunk_count_401": "0"}},
		{name: "unavailable foreign semester", metadata: map[string]string{"catalog_exam_unavailable_semester_ids": "999"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "snapshot.sqlite")
			raw, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			fixture, err := os.ReadFile("../../tests/fixtures/static-loader-snapshot.sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = raw.Exec(string(fixture)); err != nil {
				t.Fatal(err)
			}
			if tc.mutation != "" {
				if _, err = raw.Exec(tc.mutation); err != nil {
					t.Fatal(err)
				}
			}
			source, err := snapshot.OpenDatabase(path)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			metadata, err := source.Metadata(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range tc.metadata {
				metadata[key] = value
			}
			result, err := ValidateCompleteness(t.Context(), source, metadata)
			if (err == nil) != tc.valid {
				t.Fatalf("%+v %v", result, err)
			}
			if tc.name == "complete" && (len(result.SectionJwIDs) != 1 || result.SectionJwIDs[0] != 101 || len(result.ExamSemesterJwIDs) != 1) {
				t.Fatalf("scope %+v", result)
			}
			if tc.name == "safe unavailable curriculum" && len(result.SectionSemesterJwIDs) != 0 {
				t.Fatal("unavailable curriculum in destructive scope")
			}
		})
	}
}
func TestSnapshotTimestampAndMappedIdentity(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, input := range []string{"", "2026-12-03", "2026-12-03T00:15:00.001Z", "2026-12-03T00:16:00Z"} {
		if _, err := ParseSnapshotTime(input, now); err == nil {
			t.Fatal("invalid timestamp accepted")
		}
	}
	if _, err := ParseSnapshotTime("2026-12-03T08:00:00+08:00", now); err != nil {
		t.Fatal(err)
	}
	if parsed, err := ParseSnapshotTime("2026-12-03T00:15:00.000999Z", now); err != nil || !parsed.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("millisecond cutoff: %v %v", parsed, err)
	}
	// A far-future generation must be rejected before even reading the
	// source tables or attempting a transaction.
	future := academicFixture(t, `UPDATE metadata SET value='2099-01-01T00:00:00Z' WHERE key='generated_at';
		DROP TABLE upstream_fetches;`)
	if _, err := RunImport(t.Context(), nil, ImportConfig{Path: future, SHA256: strings.Repeat("1", 64)}); err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("expected the future-clock gate before any table reads: %v", err)
	}
	if err := ValidateMappedSections([]int64{1}, []SectionBuild{{Section: Section{JwID: 1}}}); err != nil {
		t.Fatal(err)
	}
	for _, mapped := range [][]SectionBuild{nil, {{Section: Section{JwID: 2}}}, {{Section: Section{JwID: 1}}, {Section: Section{JwID: 1}}}} {
		if err := ValidateMappedSections([]int64{1}, mapped); err == nil {
			t.Fatal("incomplete mapping accepted")
		}
	}
}
