import {
  loadCatalogLookups,
  loadCourses,
  loadDepartments,
  loadScheduleLookups,
  loadSemesters,
} from "./catalog-plan";
import { loadCatalogProfiles, officialCourseBuilds } from "./catalog-profiles";
import { collectCodeOnlyDepartmentPlaceholders } from "./department-placeholder";
import {
  importGroupDigest,
  profilesInJsonOrder,
  semesterImportDigests,
} from "./import-groups";
import { loadScheduleInfrastructure } from "./infrastructure-plan";
import type {
  AdminClassSectionPair,
  SectionTeacherPair,
  TeacherAssignmentBuild,
} from "./mappers";
import { loadExams, loadScheduleData, loadSections } from "./section-plan";
import type { Snapshot } from "./snapshot";
import { loadTeachers } from "./teacher-plan";
import {
  validateMappedSectionJwIds,
  type SnapshotCompleteness,
} from "./validation";

export const sectionReferenceGroup = "section-reference-data";
export const sectionCoreGroup = "section-page-core";

export function buildAcademicPlan(
  snapshot: Snapshot,
  completeness: SnapshotCompleteness,
) {
  snapshot.readTables.clear();
  const allSectionJwIds = new Set<number>();
  const sectionTeacherPairs: SectionTeacherPair[] = [];
  const teacherAssignments: TeacherAssignmentBuild[] = [];
  const adminClassSectionPairs: AdminClassSectionPair[] = [];

  const { campuses, roomTypes, buildings, rooms, adminClasses } =
    loadScheduleInfrastructure(snapshot);

  snapshot.clearCachedRows();
  Bun.gc(true);
  const semesters = loadSemesters(snapshot);
  const departments = loadDepartments(snapshot);

  const { courses, courseJwIdByParentId } = loadCourses(snapshot);
  const catalogLookups = loadCatalogLookups(snapshot);

  snapshot.clearCachedRows([
    "catalog_teach_lesson_list_for_teach_courseCategory",
    "catalog_teach_lesson_list_for_teach_courseClassify",
    "catalog_teach_lesson_list_for_teach_courseGradation",
    "catalog_teach_lesson_list_for_teach_courseType",
    "catalog_teach_lesson_list_for_teach_education",
    "catalog_teach_lesson_list_for_teach_classType",
  ]);

  const { teacherTitles, teacherLessonTypes, examBatches } =
    loadScheduleLookups(snapshot);

  const { teachers, catalogTeacherJwIdBySectionName } = loadTeachers(snapshot);

  const sections = loadSections(
    snapshot,
    completeness.catalogMinSemester,
    courseJwIdByParentId,
    catalogTeacherJwIdBySectionName,
    sectionTeacherPairs,
  );
  for (const section of sections) allSectionJwIds.add(section.jwId);
  validateMappedSectionJwIds(
    completeness.sectionJwIds,
    sections.map((section) => section.jwId),
  );
  snapshot.clearCachedRows([
    "catalog_teach_lesson_list_for_teach",
    "catalog_teach_lesson_list_for_teach_course",
    "catalog_teach_lesson_list_for_teach_openDepartment",
    "catalog_teach_lesson_list_for_teach_examMode",
    "catalog_teach_lesson_list_for_teach_teachLang",
    "catalog_teach_lesson_list_for_teach_dateTimePlacePersonText",
    "catalog_teach_lesson_list_for_teach_adminClasses",
    "catalog_teach_lesson_list_for_teach_teacherAssignmentList",
  ]);
  const departmentPlaceholders = collectCodeOnlyDepartmentPlaceholders(
    departments,
    sections,
    teachers,
  );

  const { scheduleGroups, schedules, scheduleInfrastructureTeacherPairs } =
    loadScheduleData(
      snapshot,
      allSectionJwIds,
      teacherAssignments,
      adminClassSectionPairs,
    );
  snapshot.clearCachedRows();
  // Release normalized row graphs before allocating the next import phase.
  Bun.gc(true);

  for (const pair of scheduleInfrastructureTeacherPairs) {
    sectionTeacherPairs.push(pair);
  }

  const examSemesterJwIds = new Set(completeness.examSemesterJwIds);
  const exams = loadExams(
    snapshot,
    new Set(
      sections
        .filter((section) => examSemesterJwIds.has(section.semesterCode))
        .map((section) => section.jwId),
    ),
  );
  snapshot.clearCachedRows();
  // Release normalized row graphs before allocating the next import phase.
  Bun.gc(true);
  const plan = {
    sections,
    scheduleGroups,
    sectionTeacherPairs,
    teacherAssignments,
    adminClassSectionPairs,
    exams,
  };
  const groupDigests = semesterImportDigests(
    sections,
    examSemesterJwIds,
    schedules,
    [
      scheduleGroups,
      sectionTeacherPairs,
      teacherAssignments,
      adminClassSectionPairs,
      exams,
    ],
  );
  Bun.gc(true);
  const officialProfiles = loadCatalogProfiles(snapshot);
  Bun.gc(true);
  const officialProfileCount =
    officialProfiles.courses.length +
    officialProfiles.sections.length +
    officialProfiles.courseIdentityConflicts +
    officialProfiles.sectionIdentityConflicts;
  const officialOnlyCourses = officialCourseBuilds(courses, officialProfiles);
  groupDigests.set(
    "official-profiles",
    importGroupDigest([
      profilesInJsonOrder(officialProfiles.courses),
      profilesInJsonOrder(officialProfiles.sections),
      courses.map(({ jwId, code }) => [jwId, code]),
      sections.map(({ jwId, code, courseJwId, semesterCode }) => [
        jwId,
        code,
        courseJwId,
        semesterCode,
      ]),
      [
        officialProfiles.courseIdentityConflicts,
        officialProfiles.sectionIdentityConflicts,
      ],
    ]),
  );
  // Section pages join these shared records across semesters. Track their
  // mapped content independently of Young and Blackboard snapshot updates.
  groupDigests.set(
    sectionReferenceGroup,
    importGroupDigest([
      semesters,
      departments,
      departmentPlaceholders,
      courses,
      officialOnlyCourses,
      teachers,
      ...Object.values(catalogLookups),
      teacherTitles,
      teacherLessonTypes,
      examBatches,
      campuses,
      roomTypes,
      buildings,
      rooms,
      adminClasses,
    ]),
  );
  // Related-section previews can include classes from any semester. Include the
  // group names so removing a semester also changes the section revision.
  groupDigests.set(sectionCoreGroup, importGroupDigest([[...groupDigests]]));
  const counts = {
    semesters: semesters.length,
    departments: departments.length + departmentPlaceholders.length,
    courses: courses.length + officialOnlyCourses.length,
    sections: sections.length,
    teachers: teachers.length,
    scheduleGroups: scheduleGroups.length,
    schedules: schedules.count,
    exams: exams.length,
    rooms: rooms.length,
    buildings: buildings.length,
    campuses: campuses.length,
    adminClasses: adminClasses.length,
  };
  // The next generation needs reference rows to reconcile database IDs.
  // Leave profile payloads and all semester-sized collections in this job.
  const reference = {
    inputs: [...snapshot.readTables],
    semesters,
    departments,
    departmentPlaceholders,
    courses,
    catalogLookups,
    teacherTitles,
    teacherLessonTypes,
    examBatches,
    teachers,
    campuses,
    roomTypes,
    buildings,
    rooms,
    adminClasses,
    groupDigests,
    counts,
    officialKeys: officialProfiles.courses.map(({ jwId, code }) => ({
      jwId,
      code,
    })),
    officialOnlyCourses: officialOnlyCourses.map(
      ({
        jwId,
        code,
        nameCn,
        nameEn,
        categoryName,
        classifyName,
        typeName,
      }) => ({
        jwId,
        code,
        nameCn,
        nameEn,
        categoryName,
        classifyName,
        typeName,
      }),
    ),
  };
  return {
    reference,
    history: { ...plan, schedules, officialProfiles, officialProfileCount },
  };
}
