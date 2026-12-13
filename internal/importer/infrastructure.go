package importer

import (
	"fmt"
	"reflect"
	"slices"

	"gorm.io/gorm"
)

type Campus struct {
	ID     int64   `gorm:"column:id;primaryKey"`
	JwID   int64   `gorm:"column:jwId"`
	NameCN string  `gorm:"column:nameCn"`
	NameEN *string `gorm:"column:nameEn"`
	Code   *string `gorm:"column:code"`
}

func (Campus) TableName() string { return "Campus" }

type CampusOccurrence struct {
	Semester int64
	Source   string
	Campus   Campus
}

func SelectCampuses(items []CampusOccurrence) ([]Campus, error) {
	type observation struct {
		id, semester int64
		source       string
	}
	// A campus can occur once per lesson. Only distinct term/source pairs
	// participate in selection, but repeated observations must still agree.
	seen := map[observation]Campus{}
	groups := map[int64][]CampusOccurrence{}
	for _, item := range items {
		key := observation{item.Campus.JwID, item.Semester, item.Source}
		if old, ok := seen[key]; ok {
			if !reflect.DeepEqual(old, item.Campus) {
				return nil, fmt.Errorf("campus %d has conflicting %s metadata", item.Campus.JwID, item.Source)
			}
			continue
		}
		seen[key] = item.Campus
		groups[item.Campus.JwID] = append(groups[item.Campus.JwID], item)
	}
	ids := []int64{}
	for id := range groups {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	result := make([]Campus, 0, len(ids))
	for _, id := range ids {
		group := groups[id]
		slices.SortStableFunc(group, func(a, b CampusOccurrence) int {
			if a.Semester > b.Semester {
				return -1
			}
			if a.Semester < b.Semester {
				return 1
			}
			if a.Source == b.Source {
				return 0
			}
			if a.Source == "catalog" {
				return -1
			}
			return 1
		})
		campus := Campus{JwID: id, NameCN: group[0].Campus.NameCN}
		for _, item := range group {
			if campus.NameEN == nil && item.Campus.NameEN != nil {
				campus.NameEN = item.Campus.NameEN
			}
			if campus.Code == nil && item.Campus.Code != nil {
				campus.Code = item.Campus.Code
			}
		}
		result = append(result, campus)
	}
	return result, nil
}

type RoomType struct {
	ID     int64   `gorm:"column:id;primaryKey"`
	JwID   int64   `gorm:"column:jwId"`
	NameCN string  `gorm:"column:nameCn"`
	NameEN *string `gorm:"column:nameEn"`
	Code   string  `gorm:"column:code"`
}

func (RoomType) TableName() string { return "RoomType" }

type Building struct {
	ID         int64   `gorm:"column:id;primaryKey"`
	JwID       int64   `gorm:"column:jwId"`
	NameCN     string  `gorm:"column:nameCn"`
	NameEN     *string `gorm:"column:nameEn"`
	Code       string  `gorm:"column:code"`
	CampusID   *int64  `gorm:"column:campusId"`
	CampusJwID *int64  `gorm:"-"`
}

func (Building) TableName() string { return "Building" }

type Room struct {
	ID              int64   `gorm:"column:id;primaryKey"`
	JwID            int64   `gorm:"column:jwId"`
	NameCN          string  `gorm:"column:nameCn"`
	NameEN          *string `gorm:"column:nameEn"`
	Code            string  `gorm:"column:code"`
	Floor           *int64  `gorm:"column:floor"`
	Virtual         bool    `gorm:"column:virtual"`
	SeatsForSection int64   `gorm:"column:seatsForSection"`
	Remark          *string `gorm:"column:remark"`
	Seats           int64   `gorm:"column:seats"`
	BuildingID      *int64  `gorm:"column:buildingId"`
	RoomTypeID      *int64  `gorm:"column:roomTypeId"`
	BuildingJwID    *int64  `gorm:"-"`
	RoomTypeJwID    *int64  `gorm:"-"`
}

func (Room) TableName() string { return "Room" }
func referenceID(ids map[int64]int64, key *int64, description string) (*int64, error) {
	if key == nil {
		return nil, nil
	}
	id, ok := ids[*key]
	if !ok {
		return nil, fmt.Errorf("unresolved %s JW identity %d", description, *key)
	}
	return &id, nil
}
func UpsertCampuses(tx *gorm.DB, items []Campus) (map[int64]int64, error) {
	return upsertJWRows(tx, items, "Campus", []string{"nameCn", "nameEn", "code"}, func(row Campus) int64 { return row.JwID })
}
func UpsertRoomTypes(tx *gorm.DB, items []RoomType) (map[int64]int64, error) {
	return upsertJWRows(tx, items, "RoomType", []string{"nameCn", "nameEn", "code"}, func(row RoomType) int64 { return row.JwID })
}
func UpsertBuildings(tx *gorm.DB, items []Building, campuses map[int64]int64) (map[int64]int64, error) {
	rows := append([]Building(nil), items...)
	for i := range rows {
		var err error
		rows[i].CampusID, err = referenceID(campuses, rows[i].CampusJwID, "campus")
		if err != nil {
			return nil, err
		}
	}
	return upsertJWRows(tx, rows, "Building", []string{"nameCn", "nameEn", "code", "campusId"}, func(row Building) int64 { return row.JwID })
}
func UpsertRooms(tx *gorm.DB, items []Room, buildings, types map[int64]int64) (map[int64]int64, error) {
	rows := append([]Room(nil), items...)
	for i := range rows {
		var err error
		rows[i].BuildingID, err = referenceID(buildings, rows[i].BuildingJwID, "building")
		if err != nil {
			return nil, err
		}
		rows[i].RoomTypeID, err = referenceID(types, rows[i].RoomTypeJwID, "room type")
		if err != nil {
			return nil, err
		}
	}
	return upsertJWRows(tx, rows, "Room", []string{"nameCn", "nameEn", "code", "floor", "virtual", "seatsForSection", "remark", "seats", "buildingId", "roomTypeId"}, func(row Room) int64 { return row.JwID })
}
