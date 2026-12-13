package importer

import (
	"slices"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestSectionFieldPrecedence(t *testing.T) {
	lesson := snapshot.Row{"id": int64(1), "code": "S1", "semester_id": int64(401), "stdCount": int64(20), "limitCount": int64(30), "period": int64(48), "credits": 1.5}
	children := map[string][]snapshot.Row{"course": {{"id": int64(201)}}, "adminClasses": {{"cn": "Class"}}}
	schedule := snapshot.Row{"id": int64(1)}
	required := snapshot.Row{"total": 1.5, "weeks": int64(16), "periodsPerWeek": 2.5}
	section, err := MapSection(lesson, schedule, required, []int64{1}, nil, []snapshot.Row{{"cn": "Place"}, {"cn": " "}}, children)
	if err != nil || section == nil {
		t.Fatal(err)
	}
	if section.StdCount != nil || section.LimitCount != nil {
		t.Fatal("present JW lesson fell back to catalog counts")
	}
	if section.ActualPeriods == nil || *section.ActualPeriods != 1.5 || section.PeriodsPerWeek == nil || *section.PeriodsPerWeek != 2.5 {
		t.Fatal("period precision/fallback")
	}
	if len(section.CatalogAdminClasses) != 1 || section.CatalogAdminClasses[0].NameEN != nil || len(section.SuggestScheduleWeeks) != 1 || len(section.DateTimePlacePersonText) != 1 {
		t.Fatal("JSON mapping")
	}
	section, err = MapSection(lesson, nil, nil, nil, nil, nil, children)
	if err != nil || section.StdCount == nil || *section.StdCount != 20 || section.ActualPeriods == nil || *section.ActualPeriods != 48 {
		t.Fatal("catalog fallback")
	}
	children["adminClasses"] = []snapshot.Row{{"cn": " "}}
	if _, err = MapSection(lesson, nil, nil, nil, nil, nil, children); err == nil {
		t.Fatal("nameless catalog class accepted")
	}
}

func TestWeekListPresenceAndOrder(t *testing.T) {
	source, err := snapshot.OpenDatabase(academicFixture(t, `
 CREATE TABLE week_item(parent_store_id, value);
 INSERT INTO week_item VALUES (1,'4'),(1,'bad'),(2,'bad'),(1,1),(1,4),(3,NULL),('invalid',10);
 CREATE TABLE sparse_week(parent_store_id);
 INSERT INTO sparse_week VALUES (7);
 `))
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	items, err := groupedWeeks(t.Context(), source, "week_item")
	if err != nil || len(items) != 3 || !slices.Equal(items[1], []int64{4, 1, 4}) || items[2] == nil || len(items[2]) != 0 || items[3] == nil || items[4] != nil {
		t.Fatalf("week values: %+v %v", items, err)
	}
	sparse, err := groupedWeeks(t.Context(), source, "sparse_week")
	if err != nil || sparse[7] == nil || len(sparse[7]) != 0 {
		t.Fatalf("sparse weeks: %+v %v", sparse, err)
	}
	if _, err = groupedWeeks(t.Context(), source, "week_item; SELECT 1"); err == nil {
		t.Fatal("invalid table name")
	}
}
