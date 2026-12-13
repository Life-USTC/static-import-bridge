package importer

import (
	"slices"
	"testing"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestYoungParticipation(t *testing.T) {
	source := snapshot.Row{
		"id": "001", "itemStatus": int64(34), "applyStatus": int64(28), "needApply": "0",
		"needSignInfo": true, "onlineStatus": "true", "ewSponsor": "暂无",
		"attaType": "PDF, .Pdf, JPG, ., doc-x", "rangeDeptIds": "0,01,0,",
		"businessDeptId": " 002 ", "bussinessDeptName": " Unit ", "sponsor_dictText": "School, club",
		"st": "2026-08-11 00:05", "et": "2026-08-11 01:00:00", "updateTime": "2026-08-11 02:00:00+08:00",
		"validHour": "invalid", "hours": "1.5", "itemLimitNum": "42.7", "baseContent": "<p>Intro</p>",
	}
	event := mapActivity(source, false, "{}", nil, nil)
	if event.Name != "001" || *event.ActivityStatusCode != "34" || *event.SignupStatusCode != "28" ||
		*event.RequiresSignup || !*event.RequiresSignupInfo || event.IsOnline != nil || event.ExternalSponsor != nil ||
		*event.Department != " Unit " || *event.DepartmentID != "002" || *event.Organizer != "School, club" ||
		*event.Hours != 1.5 || *event.LimitNum != 42 || *event.Description != "<p>Intro</p>" {
		t.Fatal("typed participation fields did not match the source")
	}
	if !slices.Equal(event.AllowedAttachmentTypes, TextArray{"pdf", "jpg"}) ||
		!slices.Equal(event.SignupDepartmentIDs, TextArray{"0", "01"}) ||
		!event.StartAt.Equal(time.Date(2026, 8, 10, 16, 5, 0, 0, time.UTC)) || event.EndAt.Sub(*event.StartAt) != 55*time.Minute ||
		event.UpdatedAtUpstream != nil {
		t.Fatal("attachment, scope or Shanghai time normalization changed")
	}
}

func TestYoungRoleEvidence(t *testing.T) {
	for _, tc := range []struct {
		value    any
		ids      []string
		complete bool
	}{
		{"", nil, true}, {[]any{}, nil, true}, {" a, b,a ", []string{"a", "b"}, true},
		{[]any{"a,b", "Ａ", "A", " a "}, []string{"a,b", "Ａ", "A", " a "}, true},
		{" ", nil, false}, {",", nil, false}, {"a,,b", []string{"a", "b"}, false},
		{[]any{"a", "", 3, "  "}, []string{"a"}, false},
	} {
		got := organizationMembership(tc.value)
		if got == nil || got.Complete != tc.complete || !slices.Equal(got.IDs, tc.ids) {
			t.Errorf("%v: got %+v", tc.value, got)
		}
	}
	if organizationMembership(nil) != nil || organizationMembership(123) != nil {
		t.Fatal("unknown source cannot clear a membership")
	}
}

const nestedYoungFixture = `
DROP TABLE young_event_payloads;
DROP TABLE young_student_series_items;
DROP TABLE young_student_title_history;
CREATE TABLE young_mobile_item_enrolment_list_result_records(store_id,fetch_id,id,organizer,itemName);
CREATE TABLE young_mobile_item_end_list_result_records(id,itemName);
INSERT INTO young_mobile_item_end_list_result_records VALUES ('event','old'),('other','historical');
INSERT INTO young_mobile_item_enrolment_list_result_records VALUES (5,1,'event',NULL,'current');
CREATE TABLE young_mobile_item_enrolment_list_result_records_organizer(parent_store_id,position,value);
INSERT INTO young_mobile_item_enrolment_list_result_records_organizer VALUES (5,1,'B'),(5,0,'A,A');
CREATE TABLE young_mobile_item_enrolment_list_result_records_itemPlaceDTO(parent_store_id, store_id, notes);
INSERT INTO young_mobile_item_enrolment_list_result_records_itemPlaceDTO VALUES(5,6,'hall');
CREATE TABLE young_mobile_item_enrolment_list_result_records_itemPlaceDTO_places(parent_store_id,position,placeInfo,placeSt,placeEt,raw);
INSERT INTO young_mobile_item_enrolment_list_result_records_itemPlaceDTO_places VALUES
 (6,2,NULL,NULL,'end',3),(6,1,'second',NULL,NULL,2),(6,0,NULL,'start',NULL,1);
`

func TestYoungLegacyNestedLists(t *testing.T) {
	source := youngReceiptDB(t, nestedYoungFixture)
	if events, err := LoadYoungEvents(t.Context(), source, nil); err != nil || events != nil {
		t.Fatal("builder-free publication must not write Young")
	}
	events, err := LoadYoungEvents(t.Context(), source, historyMetadata())
	if err != nil || len(events) != 2 || !events[0].IsActive || events[1].IsActive {
		t.Fatalf("invalid listing precedence: %v", err)
	}
	e := events[0]
	if len(e.Places) != 2 || *e.Places[0].Starts != "start" || *e.Places[1].Name != "second" ||
		!slices.Equal(e.roles["organizer"].IDs, []string{"A,A", "B"}) || len(e.UpstreamOrganizerIDs) != 0 {
		t.Fatal("lost source boundaries or venue order")
	}
	const expected = `{"id":"event","organizer":["A,A","B"],"itemName":"current","itemPlaceDTO":{"notes":"hall","places":[{"placeInfo":null,"placeSt":"start","placeEt":null,"raw":1},{"placeInfo":"second","placeSt":null,"placeEt":null,"raw":2},{"placeInfo":null,"placeSt":null,"placeEt":"end","raw":3}]}}`
	if e.RawJSON != expected {
		t.Fatalf("reconstructed source changed: %s", e.RawJSON)
	}
	for _, mutation := range []string{
		"UPDATE young_mobile_item_enrolment_list_result_records SET organizer='both';",
		"UPDATE young_mobile_item_enrolment_list_result_records_organizer SET position=0;",
		"UPDATE young_mobile_item_enrolment_list_result_records_organizer SET position=2 WHERE position=1;",
		"UPDATE young_mobile_item_enrolment_list_result_records_organizer SET value=123;",
	} {
		if _, err := LoadYoungEvents(t.Context(), youngReceiptDB(t, nestedYoungFixture+mutation), historyMetadata()); err == nil {
			t.Errorf("accepted malformed child rows: %s", mutation)
		}
	}
}

func TestYoungPublicationClock(t *testing.T) {
	source := youngReceiptDB(t, nestedYoungFixture)
	meta := historyMetadata()
	meta["generated_at"] = "2026-12-12T01:00:00Z"
	stamp, err := YoungSnapshotSyncedAt(t.Context(), source, meta)
	if err != nil || stamp == nil || stamp.Format(time.RFC3339) != meta["young_events_synced_at"] {
		t.Fatal("source clock replaced by publication time")
	}
	checks := []map[string]string{
		{"young_events_mode": "partial", "young_events_synced_at": meta["young_events_synced_at"]},
		{"young_events_mode": "full", "young_events_synced_at": "2026-12-01T00:00:00"},
	}
	for _, m := range checks {
		if stamp, err := YoungSnapshotSyncedAt(t.Context(), source, m); stamp != nil || err != nil {
			t.Fatal("unsafe source timestamp accepted")
		}
	}
	partial := youngReceiptDB(t, nestedYoungFixture+"DROP TABLE young_mobile_item_end_list_result_records;")
	if stamp, err := YoungSnapshotSyncedAt(t.Context(), partial, meta); stamp != nil || err != nil {
		t.Fatal("one list cannot establish complete availability")
	}
}
