package importer

import (
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"testing"
)

func TestSectionFieldPrecedence(t *testing.T) {
	lesson := snapshot.Row{"id": int64(1), "code": "S1", "semester_id": int64(401), "stdCount": int64(20), "limitCount": int64(30), "period": int64(48), "credits": 1.5}
	children := map[string][]snapshot.Row{"course": {{"id": int64(201)}}, "adminClasses": {{"cn": "Class"}}}
	schedule := snapshot.Row{"id": int64(1)}
	required := snapshot.Row{"total": 1.5, "weeks": int64(16), "periodsPerWeek": 2.5}
	section, err := MapSection(lesson, schedule, required, []snapshot.Row{{"value": "1"}, {"value": "bad"}}, nil, []snapshot.Row{{"cn": "Place"}, {"cn": " "}}, children)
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
