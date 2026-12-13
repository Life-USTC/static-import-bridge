package importer

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const youngReuseFixture = `
CREATE TABLE young_mobile_item_enrolment_list_result_records(id,fetch_id,itemName);
INSERT INTO young_mobile_item_enrolment_list_result_records VALUES ('replay-control',11,'expected');
CREATE TABLE young_mobile_item_end_list_result_records(id,fetch_id,itemName);
CREATE TABLE young_event_payloads(young_id,fetch_id,payload_json);
INSERT INTO young_event_payloads VALUES ('replay-control',11,'{"id":"replay-control"}');
CREATE TABLE young_student_series_items(young_id,parent_id,observed_at,fetch_id,payload_json);
CREATE TABLE young_student_title_history(young_id,fetch_id,payload_json);
CREATE TABLE young_referenced_organization_names(id,title,fetch_id);
ALTER TABLE upstream_fetches ADD COLUMN url;
ALTER TABLE upstream_fetches ADD COLUMN fetched_at;
INSERT INTO upstream_fetches(id,source,ok,url,fetched_at) VALUES
 (11,'young_mobile_item_enrolment_list',1,'https://young.ustc.edu.cn/login/wisdom-group-learning-bg/mobile/item/enrolmentList','2025-12-31T23:30:00Z');
INSERT INTO metadata VALUES ('young_events_mode','full'),('young_events_synced_at','2025-12-31T23:30:00Z');
`

func TestPostgresYoungReuseRequiresCommittedEvidence(t *testing.T) {
	tx := restrictedFixture(t)
	ctx := t.Context()
	cache := &AcademicCache{}
	control, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	var dbstat bool
	if err = control.QueryRow("SELECT sqlite_compileoption_used('ENABLE_DBSTAT_VTAB')").Scan(&dbstat); err != nil {
		t.Fatal(err)
	}
	older := time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC)
	if err := Record(tx, "global", Generation{older, strings.Repeat("0", 64), 9}, &older); err != nil {
		t.Fatal(err)
	}
	run := func(minute int, mutation string, dryRun bool) (Report, error) {
		t.Helper()
		stamp := fmt.Sprintf("UPDATE metadata SET value='2026-01-01T00:%02d:00.000Z' WHERE key='generated_at';", minute)
		path := academicFixture(t, youngReuseFixture+stamp+mutation)
		id, err := snapshot.FileIdentity(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return RunImport(ctx, tx, ImportConfig{Path: path, SHA256: id.SHA256, Reuse: cache, DryRun: dryRun})
	}
	apply := func(minute int) {
		t.Helper()
		report, err := run(minute, "", false)
		if err != nil || report.Outcome != "committed" || report.PlannedRecordCounts["youngEvents"] != 1 {
			t.Fatalf("generation %d, outcome %q, planned %v: %v", minute, report.Outcome, report.PlannedRecordCounts, err)
		}
		if entry := cache.young.Load(); dbstat && (entry == nil || entry.generation.SHA256 != report.Snapshot.SHA256) {
			t.Fatal("missed committed generation")
		}
	}
	apply(1)
	apply(2)
	committed := cache.young.Load()
	dry, err := run(3, "", true)
	if err != nil || dry.Outcome != "rolled-back" || cache.young.Load() != committed {
		t.Fatal("dry run changed the last committed result", err)
	}
	for mutation, want := range map[string]string{
		`UPDATE young_event_payloads SET payload_json='{"id":"different"}';`: "Young source payload does not match its event",
		`UPDATE upstream_fetches SET source='unknown' WHERE id=11;`:          "invalid Young observation provenance",
	} {
		if _, err := run(3, mutation, false); err == nil || err.Error() != want || cache.young.Load() != committed {
			t.Fatalf("expected %q with original cache, got %v", want, err)
		}
	}
	// A competing generation with an older Young clock requires a full
	// write even when this worker last observed identical source pages.
	if err := tx.Model(&activityRow{}).Where(`"youngId"=?`, "replay-control").Update("name", "stale").Error; err != nil {
		t.Fatal(err)
	}
	other := Generation{time.Date(2026, 1, 1, 0, 3, 0, 0, time.UTC), strings.Repeat("f", 64), TransformRevision}
	if err := Record(tx, "global", other, &older); err != nil {
		t.Fatal(err)
	}
	apply(4)
	var event activityRow
	if err := tx.Where(`"youngId"=?`, "replay-control").Take(&event).Error; err != nil || event.Name != "expected" {
		t.Fatal("did not restore the newer Young data", err)
	}
	partial, err := run(5, `UPDATE metadata SET value='partial' WHERE key='young_events_mode';`, false)
	if err != nil || partial.Outcome != "committed" || cache.young.Load() != nil {
		t.Fatal("partial snapshot retained a full-source result", err)
	}
}
