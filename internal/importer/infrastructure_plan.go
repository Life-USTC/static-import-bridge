package importer

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

type pair struct {
	key   string
	value any
}

// JSON objects retain the mapper's property order and omit undefined values.
// These keys are compared by UTF-16 units, as in the existing JS selectors.
func objectKey(fields ...pair) json.RawMessage {
	present := make(profileObject, 0, len(fields))
	for _, f := range fields {
		if f.value == nil {
			continue
		}
		v := reflect.ValueOf(f.value)
		if v.Kind() == reflect.Pointer && v.IsNil() {
			continue
		}
		present = append(present, f)
	}
	encoded, _ := encodeProfileJSON(present)
	return json.RawMessage(encoded)
}

func roomKey(r Room) json.RawMessage {
	return objectKey(pair{"jwId", r.JwID}, pair{"nameCn", r.NameCN}, pair{"nameEn", r.NameEN}, pair{"code", r.Code}, pair{"floor", r.Floor}, pair{"virtual", r.Virtual}, pair{"seatsForSection", r.SeatsForSection}, pair{"remark", r.Remark}, pair{"seats", r.Seats}, pair{"buildingJwId", r.BuildingJwID}, pair{"roomTypeJwId", r.RoomTypeJwID})
}
func buildingKey(b Building) json.RawMessage {
	return objectKey(pair{"jwId", b.JwID}, pair{"nameCn", b.NameCN}, pair{"nameEn", b.NameEN}, pair{"code", b.Code}, pair{"campusJwId", b.CampusJwID})
}
func campusKey(c Campus) json.RawMessage {
	return objectKey(pair{"jwId", c.JwID}, pair{"nameCn", c.NameCN}, pair{"nameEn", c.NameEN}, pair{"code", c.Code})
}
func roomTypeKey(r RoomType) json.RawMessage {
	return objectKey(pair{"jwId", r.JwID}, pair{"nameCn", r.NameCN}, pair{"nameEn", r.NameEN}, pair{"code", r.Code})
}

type RoomOccurrence struct {
	Semester int64
	Room     Room
	Building *Building
	Campus   *Campus
	RoomType *RoomType
}

func (o RoomOccurrence) key() json.RawMessage {
	fields := []pair{{"semesterCode", o.Semester}, {"room", roomKey(o.Room)}}
	if o.Building != nil {
		fields = append(fields, pair{"building", buildingKey(*o.Building)})
	}
	if o.Campus != nil {
		fields = append(fields, pair{"campus", campusKey(*o.Campus)})
	}
	if o.RoomType != nil {
		fields = append(fields, pair{"roomType", roomTypeKey(*o.RoomType)})
	}
	return objectKey(fields...)
}

// Serialize only tied observations, using the same order as group digests.
func newer[T interface{ key() json.RawMessage }](semester int64, item T, oldSemester int64, old T) bool {
	return semester > oldSemester || (semester == oldSemester && compareWire(string(item.key()), string(old.key())) > 0)
}

type typeOccurrence struct {
	semester int64
	roomType RoomType
}

func (o typeOccurrence) key() json.RawMessage {
	return objectKey(pair{"semesterCode", o.semester}, pair{"roomType", roomTypeKey(o.roomType)})
}

type Infrastructure struct {
	Campuses     []Campus
	RoomTypes    []RoomType
	Buildings    []Building
	Rooms        []Room
	AdminClasses []AdminClass
}

func mapCampus(row snapshot.Row) *Campus {
	id, ok := integer(row["id"])
	name := text(row["nameZh"])
	if !ok || name == "" {
		return nil
	}
	return &Campus{JwID: id, NameCN: name, NameEN: optionalText(row["nameEn"]), Code: optionalText(row["code"])}
}
func mapRoomType(row snapshot.Row) *RoomType {
	id, ok := integer(row["id"])
	name, code := text(row["nameZh"]), text(row["code"])
	if !ok || name == "" || code == "" {
		return nil
	}
	return &RoomType{JwID: id, NameCN: name, NameEN: optionalText(row["nameEn"]), Code: code}
}
func mapRoom(row, building, roomType snapshot.Row) *Room {
	id, ok := integer(row["id"])
	name, code := text(row["nameZh"]), text(row["code"])
	if !ok || name == "" || code == "" {
		return nil
	}
	virtual := boolean(row["virtual"])
	seats, _ := integer(row["seats"])
	forSection, _ := integer(row["seatsForLesson"])
	return &Room{JwID: id, NameCN: name, NameEN: optionalText(row["nameEn"]), Code: code, Floor: intPointer(row["floor"]), Virtual: virtual != nil && *virtual, SeatsForSection: forSection, Remark: optionalText(row["remark"]), Seats: seats, BuildingJwID: intPointer(building["id"]), RoomTypeJwID: intPointer(roomType["id"])}
}
func LoadInfrastructure(ctx context.Context, source *snapshot.Database) (Infrastructure, error) {
	var result Infrastructure
	rooms, buildings := map[int64]RoomOccurrence{}, map[int64]RoomOccurrence{}
	types := map[int64]typeOccurrence{}
	err := source.EachRoom(ctx, func(semester int64, row, buildingRow, campusRow, typeRow snapshot.Row) error {
		room := mapRoom(row, buildingRow, typeRow)
		if room == nil {
			return nil
		}
		occurrence := RoomOccurrence{Semester: semester, Room: *room, Campus: mapCampus(campusRow), RoomType: mapRoomType(typeRow)}
		if id, ok := integer(buildingRow["id"]); ok && text(buildingRow["nameZh"]) != "" && text(buildingRow["code"]) != "" {
			occurrence.Building = &Building{JwID: id, NameCN: text(buildingRow["nameZh"]), NameEN: optionalText(buildingRow["nameEn"]), Code: text(buildingRow["code"]), CampusJwID: intPointer(campusRow["id"])}
		}
		if old, exists := rooms[room.JwID]; !exists || newer(semester, occurrence, old.Semester, old) {
			rooms[room.JwID] = occurrence
		}
		if b := occurrence.Building; b != nil {
			if old, exists := buildings[b.JwID]; !exists || newer(semester, occurrence, old.Semester, old) {
				buildings[b.JwID] = occurrence
			}
		}
		if r := occurrence.RoomType; r != nil {
			incoming := typeOccurrence{semester, *r}
			if old, exists := types[r.JwID]; !exists || newer(semester, incoming, old.semester, old) {
				types[r.JwID] = incoming
			}
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	err = source.Each(ctx, "jw_room_types", func(row snapshot.Row) error {
		r := mapRoomType(row)
		semester, ok := integer(row["semester_id"])
		if r == nil || !ok {
			return fmt.Errorf("invalid supplemental room type")
		}
		incoming := typeOccurrence{semester, *r}
		if old, exists := types[r.JwID]; !exists || newer(semester, incoming, old.semester, old) {
			types[r.JwID] = incoming
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	campusOccurrences := []CampusOccurrence{}
	for _, key := range sortedKeys(rooms) {
		result.Rooms = append(result.Rooms, rooms[key].Room)
	}
	for _, key := range sortedKeys(buildings) {
		item := buildings[key]
		result.Buildings = append(result.Buildings, *item.Building)
		if item.Campus != nil {
			campusOccurrences = append(campusOccurrences, CampusOccurrence{item.Semester, "building", *item.Campus})
		}
	}
	for _, key := range sortedKeys(types) {
		result.RoomTypes = append(result.RoomTypes, types[key].roomType)
	}
	lessons := map[int64]snapshot.Row{}
	err = source.Each(ctx, "jw_ws_schedule_table_datum_result_lessonList", func(row snapshot.Row) error {
		if id, ok := integer(row["id"]); ok {
			lessons[id] = row
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	catalog := map[int64]snapshot.Row{}
	err = source.Each(ctx, "catalog_teach_lesson_list_for_teach_campus", func(row snapshot.Row) error {
		if id, ok := integer(row["parent_store_id"]); ok {
			if _, exists := catalog[id]; !exists {
				catalog[id] = row
			}
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	err = source.Each(ctx, "catalog_teach_lesson_list_for_teach", func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		parent, hasParent := integer(row["store_id"])
		if !ok || !hasParent {
			return nil
		}
		campusID, hasCampus := integer(lessons[id]["campusId"])
		name := text(catalog[parent]["cn"])
		if !hasCampus || name == "" {
			return nil
		}
		semester, _ := integer(row["semester_id"])
		campusOccurrences = append(campusOccurrences, CampusOccurrence{semester, "catalog", Campus{JwID: campusID, NameCN: name, NameEN: optionalText(catalog[parent]["en"])}})
		return nil
	})
	if err != nil {
		return result, err
	}
	result.Campuses, err = SelectCampuses(campusOccurrences)
	if err != nil {
		return result, err
	}
	result.AdminClasses, err = LoadAdminClasses(ctx, source)
	return result, err
}
func sortedKeys[T any](items map[int64]T) []int64 {
	keys := make([]int64, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
