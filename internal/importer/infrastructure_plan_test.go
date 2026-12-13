package importer

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestInfrastructureSnapshotCohorts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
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
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	baseline, err := LoadInfrastructure(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline.Rooms) != 1 || len(baseline.Buildings) != 1 || len(baseline.Campuses) != 1 || baseline.Rooms[0].BuildingJwID == nil {
		t.Fatalf("fixture %+v", baseline)
	}
	roomID := baseline.Rooms[0].JwID
	_, err = raw.Exec(`ALTER TABLE jw_ws_schedule_table_datum_result_scheduleList_room ADD COLUMN nameEn;
 UPDATE jw_ws_schedule_table_datum_result_scheduleList_room SET nameEn='Old English';
 INSERT INTO jw_ws_schedule_table_datum_result_scheduleList_room(parent_store_id,store_id,semester_id,id,code,nameZh,seats,seatsForLesson,virtual) SELECT parent_store_id,store_id,402,id,code,'New room',0,0,0 FROM jw_ws_schedule_table_datum_result_scheduleList_room;
 INSERT INTO jw_room_types(id,semester_id,code,nameZh) VALUES(24,402,'NEW','Supplemental type');
 ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_adminclasses ADD COLUMN id;
 ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_adminclasses ADD COLUMN code;
 ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_adminclasses ADD COLUMN nameZh;
 ALTER TABLE jw_ws_schedule_table_datum_result_lessonList_adminclasses ADD COLUMN nameEn;
 INSERT INTO jw_ws_schedule_table_datum_result_lessonList_adminclasses(id,semester_id,code,nameZh,nameEn) VALUES(99,401,'A','Old class','Old English'),(99,402,'A','New class',NULL);
 `)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := LoadInfrastructure(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.Rooms) != 1 || selected.Rooms[0].JwID != roomID || selected.Rooms[0].NameCN != "New room" || selected.Rooms[0].NameEN != nil || selected.Rooms[0].BuildingJwID != nil || selected.Rooms[0].Seats != 0 {
		t.Fatalf("new cohort did not replace whole room %+v", selected.Rooms)
	}
	matched := false
	for _, roomType := range selected.RoomTypes {
		if roomType.JwID == 24 {
			matched = roomType.NameCN == "Supplemental type"
		}
	}
	if !matched {
		t.Fatal("supplemental room type not selected")
	}
	if len(selected.AdminClasses) != 1 || selected.AdminClasses[0].NameCN != "New class" || selected.AdminClasses[0].NameEN != nil {
		t.Fatalf("admin classes %+v", selected.AdminClasses)
	}
	if _, err = raw.Exec(`INSERT INTO jw_ws_schedule_table_datum_result_lessonList_adminclasses(id,semester_id,code,nameZh) VALUES(99,403,'CONFLICT','Other')`); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadAdminClasses(t.Context(), source); err == nil {
		t.Fatal("conflicting admin class code accepted")
	}
}
func TestInfrastructureSelectionWireKey(t *testing.T) {
	// Property order and omitted optional fields match JSON.stringify mapper output.
	room := Room{JwID: 1, NameCN: "中文", Code: "R"}
	expected := `{"semesterCode":401,"room":{"jwId":1,"nameCn":"中文","code":"R","virtual":false,"seatsForSection":0,"seats":0}}`
	if got := string((RoomOccurrence{Semester: 401, Room: room}).key()); got != expected {
		t.Fatalf("wire key %s", got)
	}
}
