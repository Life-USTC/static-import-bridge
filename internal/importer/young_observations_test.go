package importer

import (
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"strings"
	"testing"
)

const historyFixture = `
DELETE FROM young_event_payloads;
DROP TABLE young_student_series_items;
DROP TABLE young_student_title_history;
CREATE TABLE young_mobile_item_enrolment_list_result_records(id,fetch_id,itemName,module,module_dictText,businessDeptId);
CREATE TABLE young_mobile_item_end_list_result_records(id,fetch_id,itemName);
INSERT INTO young_event_payloads VALUES
 ('parent',1,'{ "id": "parent", "extra": 99999999999999999 }'),
 ('ended',2,'{"id":"ended"}');
INSERT INTO young_mobile_item_enrolment_list_result_records VALUES ('parent',1,'parent activity','t','体',' 001 ');
INSERT INTO young_mobile_item_end_list_result_records VALUES ('ended',2,'ended activity');
CREATE TABLE young_student_series_items(young_id,parent_id,observed_at,payload_json);
INSERT INTO young_student_series_items VALUES
 ('child','parent','2026-11-01T00:00:00Z','{"id":"child","pid":"parent","itemName":"old"}'),
 ('child','parent','2026-12-01T00:00:00Z','{"id":"child","pid":"parent","itemName":"current","itemStatus":26,"applyStatus":26,"module":"x","module_dictText":"other","sponsor":["022","033"]}'),
 ('ended-child','ended','2026-12-01T00:00:00Z','{"id":"ended-child","pid":"ended","itemStatus":26,"applyStatus":26}'),
 ('nested','child','2026-12-01T00:00:00Z','{"id":"nested","pid":"child","itemStatus":26,"applyStatus":26}'),
 ('past','parent','2026-11-01T00:00:00Z','{"id":"past","pid":"parent","itemStatus":26,"applyStatus":26}');
CREATE TABLE young_student_title_history(young_id,payload_json);
INSERT INTO young_student_title_history VALUES
 ('child','{"id":"child","itemName":"outdated"}'),
 ('title','{"id":"title","module_dictText":"德"}');
`

func historyMetadata() map[string]string {
	return map[string]string{"young_events_mode": "full", "young_events_synced_at": "2026-12-01T00:00:00Z"}
}

func TestYoungHistoryIsNotCurrentAvailability(t *testing.T) {
	source := youngReceiptDB(t, historyFixture)
	events, err := LoadYoungEvents(t.Context(), source, historyMetadata())
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 7 {
		t.Fatalf("got %d events", len(events))
	}
	for _, e := range events {
		if e.IsActive != (e.YoungID == "parent" || e.YoungID == "child") {
			t.Errorf("unexpected availability for %s", e.YoungID)
		}
		switch e.YoungID {
		case "parent":
			if e.RawJSON != `{ "id": "parent", "extra": 99999999999999999 }` || *e.Module != "体育" || *e.ModuleCode != "t" || e.roles["organizing_unit"].IDs[0] != "001" {
				t.Error("changed parent payload or metadata")
			}
		case "child":
			if e.Name != "current" || *e.Module != "other" || strings.Join(e.UpstreamSponsorIDs, ",") != "022,033" {
				t.Error("child history overrode latest observation")
			}
		case "title":
			if e.ModuleCode != nil || *e.Module != "德" {
				t.Error("invented a source code from a label")
			}
		}
	}
}

func TestYoungObservationIdentityChecks(t *testing.T) {
	for name, mutation := range map[string]string{
		"missing":   "DELETE FROM young_event_payloads WHERE young_id='parent';",
		"wrong":     "UPDATE young_event_payloads SET payload_json='{}';",
		"duplicate": "INSERT INTO young_event_payloads SELECT * FROM young_event_payloads;",
		"orphan":    `INSERT INTO young_event_payloads VALUES ('missing',1,'{"id":"missing"}');`,
		"parent":    "UPDATE young_student_series_items SET parent_id='bad';",
		"title":     "UPDATE young_student_title_history SET payload_json='[]';",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadYoungEvents(t.Context(), youngReceiptDB(t, historyFixture+mutation), historyMetadata())
			if err == nil {
				t.Fatal("accepted mismatched observation")
			}
		})
	}
}

func TestYoungModuleIdentity(t *testing.T) {
	for code, want := range map[string]string{"d": "德育", "z": "智育", "t": "体育", "m": "美育", "l": "劳育", "D": "original"} {
		event := mapActivity(snapshot.Row{"id": "a", "module": code, "module_dictText": "original"}, false, "{}", nil, nil)
		if *event.Module != want || *event.ModuleCode != code {
			t.Errorf("module %q mismatch", code)
		}
	}
}
