package importer

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func roomReviewFixture(t *testing.T, generated, mutation string) RoomReviewInput {
	t.Helper()
	pub := makePublication(t, generated, mutation)
	reader, err := gzip.NewReader(bytes.NewReader(pub.archive))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return RoomReviewInput{Path: path, Manifest: pub.manifest}
}

func TestRoomReviewPublications(t *testing.T) {
	const first, second = "2026-01-01T00:00:00Z", "2026-01-01T00:01:00Z"
	before := roomReviewFixture(t, first, "")
	const move = `UPDATE jw_ws_schedule_table_datum_result_scheduleList_room SET id=402,code='R102',nameZh='Next room';`
	const omit = `DELETE FROM jw_ws_schedule_table_datum_result_scheduleList; DELETE FROM jw_ws_schedule_table_datum_result_scheduleList_room;`
	corrected := roomReviewFixture(t, second, move)
	retained := roomReviewFixture(t, second, move+
		`INSERT INTO metadata VALUES('curriculum_retained_semester_ids','401');`)
	unavailable := roomReviewFixture(t, second, omit+`
		DELETE FROM catalog_teach_lesson_list_for_teach;
		DELETE FROM upstream_fetches WHERE source IN ('catalog_teach_lesson_list_for_teach','jw_ws_schedule_table_datum');
		INSERT INTO upstream_fetches VALUES(5,'catalog_teach_lesson_list_for_teach','semester_id=401',0);
		INSERT INTO metadata VALUES('curriculum_unavailable_semester_ids','401');
	`)
	unavailable.Manifest.Health = "degraded"
	unavailable.Manifest.Availability.Curriculum = []int64{401}
	sectionMissing := roomReviewFixture(t, second, omit+`
		DELETE FROM catalog_teach_lesson_list_for_teach;
		DELETE FROM upstream_fetches WHERE source='jw_ws_schedule_table_datum';
		UPDATE metadata SET value='0' WHERE key='jw_schedule_expected_chunk_count_401';
	`)
	roomMissing := roomReviewFixture(t, second, `
		ALTER TABLE jw_ws_schedule_table_datum_result_scheduleList ADD COLUMN roomId INTEGER;
		UPDATE jw_ws_schedule_table_datum_result_scheduleList SET roomId=402;
		DELETE FROM jw_ws_schedule_table_datum_result_scheduleList_room;
	`)
	tests := []struct {
		name, status, afterCoverage string
		input                       RoomReviewInput
		candidates, other           int
	}{
		{"move", "compared", "observed", corrected, 1, 0},
		{"exact replay", "replay", "observed", before, 0, 0},
		{"metadata only", "unchanged", "observed", roomReviewFixture(t, second, ""), 0, 0},
		{"room label only", "unchanged", "observed", roomReviewFixture(t, second,
			`UPDATE jw_ws_schedule_table_datum_result_scheduleList_room SET nameZh='Updated label';`), 0, 0},
		{"virtual room", "compared", "observed", roomReviewFixture(t, second, move+
			`UPDATE jw_ws_schedule_table_datum_result_scheduleList_room SET virtual=1;`), 0, 1},
		{"retained", "skipped", "retained", retained, 0, 0},
		{"unavailable", "skipped", "unavailable", unavailable, 0, 0},
		{"section missing", "skipped", "section-missing", sectionMissing, 0, 0},
		{"slot omitted", "compared", "observed", roomReviewFixture(t, second, omit), 0, 1},
		{"room missing", "compared", "observed", roomMissing, 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReviewRooms(t.Context(), before, tc.input, 101)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.status || got.Before.Coverage != "observed" || got.After.Coverage != tc.afterCoverage ||
				got.SectionJwID != 101 || got.SemesterJwID != 401 || len(got.Candidates) != tc.candidates ||
				got.Candidates == nil || got.OtherBuckets != tc.other || got.AmbiguousBuckets != 0 {
				t.Fatalf("unexpected review: %+v", got)
			}
			if tc.candidates > 0 && got.Candidates[0] != (RoomCandidate{701, "2025-09-01", 1, 1, 750, 925, 401, 402}) {
				t.Fatalf("unexpected room candidate: %+v", got.Candidates[0])
			}
			identity, err := snapshot.FileIdentity(t.Context(), tc.input.Path)
			if err != nil || identity != tc.input.Manifest.Snapshot {
				t.Fatalf("review changed the input: %+v, %v", identity, err)
			}
		})
	}
	badHash := corrected
	badHash.Manifest.Snapshot.SHA256 = strings.Repeat("f", 64)
	badTime := corrected
	badTime.Manifest.GeneratedAt = "2026-01-01T00:03:00Z"
	badScope := corrected
	badScope.Manifest.Availability.Curriculum = []int64{401}
	groupMissing := roomReviewFixture(t, second, `DELETE FROM jw_ws_schedule_table_datum_result_scheduleGroupList;`)
	wrongSemester := roomReviewFixture(t, second, `UPDATE jw_ws_schedule_table_datum_result_scheduleList SET semester_id=402;`)
	invalid := []struct {
		name, message string
		old, next     RoomReviewInput
	}{
		{"wrong checksum", "size or SHA-256", before, badHash},
		{"wrong timestamp", "schema or generation", before, badTime},
		{"wrong scope", "availability differs", before, badScope},
		{"unresolved group", "unresolved schedule group", before, groupMissing},
		{"slot outside semester", "schedule outside its section semester", before, wrongSemester},
		{"backwards", "after publication must follow", corrected, before},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ReviewRooms(t.Context(), tc.old, tc.next, 101); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("want %s error, got %v", tc.message, err)
			}
		})
	}
	if err := os.WriteFile(corrected.Path+"-wal", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReviewRooms(t.Context(), before, corrected, 101); err == nil || !strings.Contains(err.Error(), "sidecar") {
		t.Fatalf("accepted SQLite sidecar: %v", err)
	}
	linked := corrected
	linked.Path = filepath.Join(t.TempDir(), "symlink.sqlite")
	if err := os.Symlink(corrected.Path, linked.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReviewRooms(t.Context(), before, linked, 101); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("accepted SQLite symlink: %v", err)
	}
}

func TestRoomReviewMatchesOnlyUniqueRoomChanges(t *testing.T) {
	makeSlot := func(group, room, start, teacher int64) ScheduleBuild {
		return MapSchedule(&snapshot.ScheduleRow{
			LessonID: int64(101), GroupID: group, Date: "2026-12-16", Weekday: int64(3),
			StartTime: start, EndTime: int64(925), WeekIndex: int64(1), Periods: float64(2),
		}, &teacher, &room)
	}
	a, b := makeSlot(701, 401, 750, 301), makeSlot(701, 402, 750, 301)
	parallel := makeSlot(701, 403, 750, 301)
	movedParallel := makeSlot(701, 404, 750, 301)
	sibling := makeSlot(702, 401, 750, 301)
	movedSibling := makeSlot(702, 404, 750, 301)
	aMerged, bMerged := makeSlot(701, 401, 750, 301), makeSlot(701, 402, 750, 301)
	if err := MergeSchedule(&aMerged, makeSlot(701, 401, 750, 302)); err != nil {
		t.Fatal(err)
	}
	if err := MergeSchedule(&bMerged, makeSlot(701, 402, 750, 302)); err != nil {
		t.Fatal(err)
	}
	location := "Online"
	withCustom := b
	withCustom.CustomPlace = &location
	oldCustom := a
	oldCustom.CustomPlace = &location
	tests := []struct {
		name                         string
		before, after                []ScheduleBuild
		candidates, ambiguous, other int
	}{
		{"one room only", []ScheduleBuild{a}, []ScheduleBuild{b}, 1, 0, 0},
		{"exact sibling in another group", []ScheduleBuild{a, sibling}, []ScheduleBuild{b, sibling}, 1, 0, 0},
		{"parallel groups order and move", []ScheduleBuild{sibling, a}, []ScheduleBuild{movedSibling, b}, 2, 0, 0},
		{"ambiguous group", []ScheduleBuild{a, parallel}, []ScheduleBuild{b, movedParallel}, 0, 1, 0},
		{"ambiguous despite exact sibling", []ScheduleBuild{a, parallel}, []ScheduleBuild{b, parallel}, 0, 1, 0},
		{"parallel order only", []ScheduleBuild{a, parallel}, []ScheduleBuild{parallel, a}, 0, 0, 0},
		{"merged participants", []ScheduleBuild{aMerged}, []ScheduleBuild{bMerged}, 1, 0, 0},
		{"room and participant", []ScheduleBuild{a}, []ScheduleBuild{makeSlot(701, 402, 750, 302)}, 0, 0, 1},
		{"room and time", []ScheduleBuild{a}, []ScheduleBuild{makeSlot(701, 402, 840, 301)}, 0, 0, 2},
		{"custom override", []ScheduleBuild{oldCustom}, []ScheduleBuild{withCustom}, 0, 0, 1},
		{"omitted occurrence", []ScheduleBuild{a}, nil, 0, 0, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var result RoomReview
			result.compare(tc.before, tc.after)
			if len(result.Candidates) != tc.candidates || result.AmbiguousBuckets != tc.ambiguous || result.OtherBuckets != tc.other {
				t.Fatalf("unexpected comparison: %+v", result)
			}
			if tc.candidates == 2 {
				if groups := []int64{result.Candidates[0].ScheduleGroupJwID, result.Candidates[1].ScheduleGroupJwID}; !reflect.DeepEqual(groups, []int64{701, 702}) {
					t.Fatalf("room candidates ordered by %v", groups)
				}
			}
		})
	}
}
