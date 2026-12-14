package importer

import (
	"gorm.io/gorm"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOrganizerNormalization(t *testing.T) {
	tests := []struct{ raw, name, key string }{
		{"\uFEFF ＡＢＣ\n 组织 ", "ABC 组织", "abc 组织"},
		{" \u3000 ", "", ""},
		{"ΑΣ", "ΑΣ", "ας"},
	}
	for _, tc := range tests {
		if name, key := organizerName(&tc.raw); name != tc.name || key != tc.key {
			t.Errorf("got %q, %q", name, key)
		}
	}
}

func TestPostgresYoungFreshnessAndOrganizationEvidence(t *testing.T) {
	tx := restrictedFixture(t)
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	previous := base.Add(-time.Hour)
	generation := Generation{base, strings.Repeat("2", 64), 9}
	if err := Record(tx, "global", generation, &previous); err != nil {
		t.Fatal(err)
	}
	first := youngPlan{SyncedAt: &base}
	normalized := " Ａ  校内 "
	unit := "学校"
	event := activity{
		activityRow: activityRow{YoungID: "example", Name: "first", Organizer: &normalized, Department: &unit, RawJSON: `{"example":true}`, IsActive: true},
		roles: map[string]*membership{
			"sponsor":         {IDs: []string{"unit", "sponsor"}, Complete: true},
			"organizer":       {IDs: []string{"unit", "organization"}, Complete: true},
			"organizing_unit": {IDs: []string{"unit"}, Complete: true},
		},
	}
	first.Events = []activity{event, {activityRow: activityRow{YoungID: "drops", Name: "preserve me", RawJSON: "{}", IsActive: true}}}
	first.Names = []YoungOrganizationName{{SourceID: "sponsor", Name: "authoritative", ObservedAt: previous, SHA256: strings.Repeat("a", 64)}}
	if _, err := syncYoung(tx, first); err != nil {
		t.Fatal(err)
	}
	if err := Record(tx, "global", generation, &base); err != nil {
		t.Fatal(err)
	}
	read := func(id string) activityRow {
		var e activityRow
		if err := tx.Where(`"youngId"=?`, id).Take(&e).Error; err != nil {
			t.Fatal(err)
		}
		return e
	}
	original := read("example")
	if original.OrganizerID == nil {
		t.Fatal("lost legacy organizer")
	}
	observed := YoungObservation{"example", "active", youngOrigin + youngAPI + "/mobile/item/enrolmentList", base, `{"source":1}`}
	reused := youngPlan{Events: []activity{}, SyncedAt: &base, YoungReceipts: YoungReceipts{Observations: []YoungObservation{observed}}}
	if updated, err := syncYoung(tx, reused); err != nil || updated != nil {
		t.Fatalf("reuse: %v", err)
	}
	if read("example").SourceMissing {
		t.Fatal("archive replay retired an event")
	}
	count := func(query *gorm.DB, n int64) {
		t.Helper()
		var actual int64
		if err := query.Count(&actual).Error; err != nil || actual != n {
			t.Errorf("got count %d, expected %d: %v", actual, n, err)
		}
	}
	count(tx.Table("YoungEventObservation").Where(`"eventId"=?`, original.ID), 1)
	count(tx.Model(&youngOrganization{}).Where(`"sourceId"=? AND name=? AND "nameSourceYoungId"=?`, "unit", unit, "example"), 1)
	count(tx.Model(&youngOrgMember{}).Where(`"eventId"=?`, original.ID), 5)

	// An older import may have recorded a source link without its canonical
	// organization and membership. Repair that link outside the current list.
	historical := read("drops")
	legacyLink := youngOrgSource{historical.ID, "organizer", "restored-history", previous}
	const historicalName = `Verified, "历史组织"`
	if err := tx.Create(&legacyLink).Error; err != nil {
		t.Fatal(err)
	}

	// A complete empty sponsor list removes both sponsors. Partial or absent
	// organizer and organizing-unit data preserve the earlier observations.
	next := base.Add(time.Minute)
	name := "A 校内"
	event.Organizer = &name
	event.Name = "second"
	event.roles["sponsor"] = &membership{Complete: true}
	event.roles["organizer"] = &membership{IDs: []string{"fresh"}}
	event.roles["organizing_unit"] = nil
	plan := youngPlan{Events: []activity{event}, SyncedAt: &next}
	plan.Names = []YoungOrganizationName{
		{SourceID: "sponsor", Name: "older", ObservedAt: previous.Add(-time.Minute), SHA256: strings.Repeat("b", 64)},
		{SourceID: "unit", Name: "checked", ObservedAt: previous, SHA256: strings.Repeat("b", 64)},
		{SourceID: legacyLink.SourceID, Name: historicalName, ObservedAt: previous, SHA256: strings.Repeat("c", 64)},
	}
	observed.Payload = `{"source":2}`
	expired := observed
	expired.Source = "ended"
	expired.ObservedAt = base.Add(-31 * 24 * time.Hour)
	plan.Observations = []YoungObservation{observed, expired}
	if _, err := syncYoung(tx, plan); err != nil {
		t.Fatal(err)
	}
	updated := read("example")
	if updated.ID != original.ID || *updated.OrganizerID != *original.OrganizerID || updated.Name != "second" {
		t.Fatal("refresh changed event or organizer identity")
	}
	if old := read("drops"); old.IsActive || !old.SourceMissing || old.Name != "preserve me" {
		t.Fatal("missing activity did not preserve last observation")
	}
	for _, table := range []string{"YoungEventOrganizationSource", "YoungEventOrganizationMember"} {
		var roles []string
		if err := tx.Table(table).Where(`"eventId"=?`, original.ID).Order("role").Pluck("role", &roles).Error; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(roles, []string{"organizer", "organizer", "organizer", "organizing_unit"}) {
			t.Errorf("%s: unexpected roles %v", table, roles)
		}
	}
	count(tx.Model(&youngOrganization{}).Where(`"sourceId"=? AND name=?`, "sponsor", "authoritative"), 1)
	count(tx.Model(&youngOrganization{}).Where(`"sourceId"=? AND name=? AND "nameSourceYoungId" IS NULL`, "unit", "checked"), 1)
	count(tx.Model(&youngOrgMember{}).Where(`"eventId"=? AND role=? AND "organizationSourceId"=?`, historical.ID, legacyLink.Role, legacyLink.SourceID), 1)
	count(tx.Model(&youngOrganization{}).Where(`"sourceId"=? AND name=? AND "nameSourceSha256"=?`, legacyLink.SourceID, historicalName, strings.Repeat("c", 64)), 1)
	count(tx.Table("YoungEventObservation").Where(`"eventId"=? AND payload=?::jsonb`, original.ID, `{"source":1}`), 1)
	count(tx.Table("YoungEventObservation").Where(`"eventId"=?`, original.ID), 1)
}
