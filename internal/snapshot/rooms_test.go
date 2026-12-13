package snapshot

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
)

func roomArchive(t *testing.T, schema string) *Database {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rooms.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	source, err := OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	return source
}

func TestAlignedRoomChildren(t *testing.T) {
	const keys = "store_id INTEGER PRIMARY KEY, parent_store_id INTEGER"
	for _, tc := range []struct {
		name, schema, rows string
		aligned            bool
	}{
		{"aligned", keys, "(1,1),(3,3)", true},
		{"shifted", keys, "(1,1),(3,2)", false},
		{"missing parent", keys, "(1,NULL)", false},
		{"malformed", keys, "(1,'unknown')", false},
		{"text affinity", "store_id INTEGER PRIMARY KEY, parent_store_id TEXT", "(1,'01')", false},
		{"no key", "store_id INTEGER, parent_store_id INTEGER", "(1,1),(1,1)", false},
		{"composite", "store_id INTEGER, parent_store_id INTEGER, PRIMARY KEY(parent_store_id, store_id)", "(1,1)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := roomArchive(t, "CREATE TABLE children ("+tc.schema+"); INSERT INTO children VALUES "+tc.rows)
			aligned, err := alignedRoomChildren(source.db.WithContext(t.Context()), "children")
			if err != nil || aligned != tc.aligned {
				t.Fatalf("aligned=%v, want %v: %v", aligned, tc.aligned, err)
			}
		})
	}
}

func TestRoomJoinsPreserveParentsAndSemesters(t *testing.T) {
	const keys = "(store_id INTEGER PRIMARY KEY, parent_store_id INTEGER, semester_id, id);"
	const building = scheduleRooms + "_building"
	const campus = building + "_campus"
	const kind = scheduleRooms + "_roomType"
	source := roomArchive(t, `
CREATE TABLE `+scheduleRooms+keys+`
CREATE TABLE `+building+keys+`
CREATE TABLE `+campus+keys+`
CREATE TABLE `+kind+keys+`
INSERT INTO `+scheduleRooms+` VALUES (1,11,'010',101),(2,12,20,102),(3,13,NULL,103);
INSERT INTO `+building+` VALUES (1,1,10,201),(2,2,10,202),(3,3,'0',203);
INSERT INTO `+campus+` VALUES (1,1,'10',301),(2,2,20,302),(3,3,NULL,303);
INSERT INTO `+kind+` VALUES (1,2,20,402),(2,1,10,401),(4,1,10,404);`)
	got := map[int64][4]any{}
	err := source.EachRoom(t.Context(), func(term int64, room, building, campus, kind Row) error {
		if _, duplicate := got[term]; duplicate {
			t.Fatalf("multiple observations for semester %d", term)
		}
		got[term] = [4]any{room["id"], building["id"], campus["id"], kind["id"]}
		return nil
	})
	want := map[int64][4]any{
		10: {int64(101), int64(201), int64(301), int64(401)},
		20: {int64(102), nil, nil, int64(402)},
		0:  {int64(103), int64(203), int64(303), nil},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v: %v", got, want, err)
	}
}
