package importer

import (
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestDepartmentTreeIdentityAndReachability(t *testing.T) {
	root := snapshot.Row{"id": int64(1), "store_id": int64(10), "code": " C1 ", "nameZh": "College", "isCollege": "true"}
	child := snapshot.Row{"id": int64(2), "store_id": int64(20), "parent_store_id": int64(10), "code": "D1", "name": "Department"}
	orphan := snapshot.Row{"id": int64(3), "parent_store_id": int64(999), "code": "O1", "name": "Orphan"}
	// Cycle ends at an already-visited identical identity.
	cycle := snapshot.Row{"id": int64(1), "store_id": int64(10), "parent_store_id": int64(20), "code": "C1", "nameZh": "College", "isCollege": int64(1)}
	items, err := FlattenDepartments([]snapshot.Row{root}, []snapshot.Row{child, orphan, cycle})
	if err != nil || len(items) != 2 || items[0].Code != "C1" || items[1].NameCN != "Department" || items[1].IsCollege != nil {
		t.Fatalf("%+v %v", items, err)
	}
	for _, row := range []snapshot.Row{
		{"id": int64(1), "code": "C1", "name": "Conflicting name"},
		{"id": int64(9), "code": "C1", "name": "Conflicting identity"},
	} {
		if _, err := FlattenDepartments([]snapshot.Row{root, row}, nil); err == nil {
			t.Fatal("conflicting department accepted")
		}
	}
}
