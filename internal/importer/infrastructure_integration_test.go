package importer

import (
	"database/sql"
	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresInfrastructureRelationships(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()

	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../tests/fixtures/static-loader-snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	infrastructure, err := LoadInfrastructure(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		campuses, err := UpsertCampuses(tx, infrastructure.Campuses)
		if err != nil {
			return err
		}
		types, err := UpsertRoomTypes(tx, infrastructure.RoomTypes)
		if err != nil {
			return err
		}
		buildings, err := UpsertBuildings(tx, infrastructure.Buildings, campuses)
		if err != nil {
			return err
		}
		rooms, err := UpsertRooms(tx, infrastructure.Rooms, buildings, types)
		if err != nil {
			return err
		}
		if len(rooms) != 1 {
			t.Fatal("snapshot room not written")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		campusJW, buildingJW, typeJW := int64(501), int64(502), int64(503)
		campuses, err := UpsertCampuses(tx, []Campus{{JwID: campusJW, NameCN: "东区"}})
		if err != nil {
			return err
		}
		types, err := UpsertRoomTypes(tx, []RoomType{{JwID: typeJW, NameCN: "教室", Code: "R"}})
		if err != nil {
			return err
		}
		buildings, err := UpsertBuildings(tx, []Building{{JwID: buildingJW, NameCN: "教学楼", Code: "B", CampusJwID: &campusJW}}, campuses)
		if err != nil {
			return err
		}
		rows := []Room{{JwID: 504, NameCN: "同名教室", Code: "101", BuildingJwID: &buildingJW, RoomTypeJwID: &typeJW}, {JwID: 505, NameCN: "同名教室", Code: "101", BuildingJwID: &buildingJW, RoomTypeJwID: &typeJW}}
		rooms, err := UpsertRooms(tx, rows, buildings, types)
		if err != nil {
			return err
		}
		if rooms[504] == 0 || rooms[504] == rooms[505] {
			t.Fatal("room identities merged")
		}
		var building Building
		if err = tx.First(&building, "id = ?", buildings[buildingJW]).Error; err != nil {
			return err
		}
		if building.CampusID == nil || *building.CampusID != campuses[campusJW] {
			t.Fatal("building campus relation")
		}
		var room Room
		if err = tx.First(&room, "id = ?", rooms[504]).Error; err != nil {
			return err
		}
		if room.BuildingID == nil || *room.BuildingID != buildings[buildingJW] || room.RoomTypeID == nil || *room.RoomTypeID != types[typeJW] || room.Virtual || room.Seats != 0 {
			t.Fatalf("room %+v", room)
		}
		replay, err := UpsertRooms(tx, rows, buildings, types)
		if err != nil {
			return err
		}
		if replay[504] != rooms[504] {
			t.Fatal("room identity changed")
		}
		rows[0].BuildingJwID = nil
		rows[0].RoomTypeJwID = nil
		if _, err = UpsertRooms(tx, rows, buildings, types); err != nil {
			return err
		}
		room = Room{}
		if err = tx.First(&room, "id = ?", rooms[504]).Error; err != nil {
			return err
		}
		if room.BuildingID != nil || room.RoomTypeID != nil {
			t.Fatal("absent relations not cleared")
		}
		if _, err = UpsertRooms(tx, rows, nil, nil); err == nil {
			t.Fatal("unresolved room references accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
