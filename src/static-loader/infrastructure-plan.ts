import { selectLatestAdminClasses } from "./admin-class-selection";
import { selectCampuses } from "./campus-selection";
import {
  type AdminClassBuild,
  firstChild,
  mapAdminClass,
  mapBuilding,
  mapCampus,
  mapCampusFromSection,
  mapRoom,
  mapRoomType,
} from "./mappers";
import {
  type RoomOccurrence,
  selectLatestRoomInfrastructure,
} from "./room-selection";
import type { Snapshot } from "./snapshot";
import { asInt, type SnapshotRow } from "./snapshot-values";

export function loadScheduleInfrastructure(snapshot: Snapshot) {
  function* roomOccurrences(): Generator<RoomOccurrence> {
    for (const source of snapshot.iterateRoomHierarchy()) {
      const room = mapRoom(source.room, source.building, source.roomType);
      if (!room) continue;
      yield {
        semesterCode: source.semester,
        room,
        building: source.building && mapBuilding(source.building, source.campus),
        campus: source.campus && mapCampus(source.campus),
        roomType: source.roomType && mapRoomType(source.roomType),
      };
    }
  }
  const {
    rooms,
    buildings: selectedBuildings,
    roomTypes: selectedRoomTypes,
    campusOccurrences,
  } = selectLatestRoomInfrastructure(
    roomOccurrences(),
    snapshot.queryAll("jw_room_types").map((row) => {
      const roomType = mapRoomType(row);
      const semesterCode = asInt(row.semester_id);
      if (roomType == null || semesterCode == null) {
        throw new Error(`Invalid supplemental RoomType jwId ${row.id}`);
      }
      return { semesterCode, roomType };
    }),
  );

  const scheduleLessonByJwId = new Map<number, SnapshotRow>();
  for (const row of snapshot.queryAll(
    "jw_ws_schedule_table_datum_result_lessonList",
  )) {
    const jwId = asInt(row.id);
    if (jwId != null) scheduleLessonByJwId.set(jwId, row);
  }
  const catalogCampuses = snapshot.queryGrouped(
    "catalog_teach_lesson_list_for_teach_campus",
  );
  for (const lesson of snapshot.queryAll(
    "catalog_teach_lesson_list_for_teach",
  )) {
    const lessonJwId = asInt(lesson.id);
    const parentId = asInt(lesson.store_id);
    if (lessonJwId == null || parentId == null) continue;
    const campus = mapCampusFromSection(
      scheduleLessonByJwId.get(lessonJwId),
      firstChild(catalogCampuses, parentId),
    );
    if (campus != null) {
      campusOccurrences.push({
        campus,
        semesterCode: asInt(lesson.semester_id) ?? 0,
        source: "catalog",
      });
    }
  }

  const adminClassOccurrences: Array<{
    semesterCode: number;
    adminClass: AdminClassBuild;
  }> = [];
  for (const row of snapshot.queryAll(
    "jw_ws_schedule_table_datum_result_lessonList_adminclasses",
  )) {
    const adminClass = mapAdminClass(row);
    const semesterCode = asInt(row.semester_id);
    if (adminClass != null && semesterCode != null) {
      adminClassOccurrences.push({ semesterCode, adminClass });
    }
  }

  return {
    campuses: selectCampuses(campusOccurrences),
    roomTypes: selectedRoomTypes,
    buildings: selectedBuildings,
    rooms,
    adminClasses: selectLatestAdminClasses(adminClassOccurrences),
  };
}
