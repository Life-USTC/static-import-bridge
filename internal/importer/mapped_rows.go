package importer

import (
	"encoding/json"
	"time"
)

// These are the ordered source records covered by transform revision 11.
// PostgreSQL IDs, timestamps from the import job and fields absent upstream
// must not participate in a digest.
func wireTime(value *time.Time) *string {
	if value == nil {
		return nil
	}
	result := value.UTC().Format("2006-01-02T15:04:05.000Z")
	return &result
}

func semesterLine(v Semester) json.RawMessage {
	return objectKey(pair{"jwId", v.JwID}, pair{"nameCn", v.NameCN}, pair{"code", v.Code}, pair{"start", wireTime(v.StartDate)}, pair{"end", wireTime(v.EndDate)})
}
func departmentLine(v Department) json.RawMessage {
	return objectKey(pair{"jwId", v.JwID}, pair{"code", v.Code}, pair{"nameCn", v.NameCN}, pair{"nameEn", v.NameEN}, pair{"isCollege", v.IsCollege})
}
func placeholderLine(v DepartmentPlaceholder) json.RawMessage {
	return objectKey(pair{"code", v.Code}, pair{"nameCn", v.NameCN})
}
func lookupLine(v Lookup) json.RawMessage {
	return objectKey(pair{"nameCn", v.NameCN}, pair{"nameEn", v.NameEN})
}
func courseLine(v CourseBuild) json.RawMessage {
	return objectKey(
		pair{"jwId", v.JwID}, pair{"code", v.Code}, pair{"nameCn", v.NameCN}, pair{"nameEn", v.NameEN},
		pair{"typeName", v.Type}, pair{"categoryName", v.Category}, pair{"gradationName", v.Gradation},
		pair{"classifyName", v.Classify}, pair{"classTypeName", v.ClassType}, pair{"educationLevelName", v.Education},
	)
}
func teacherLine(v Teacher) json.RawMessage {
	// The same field order is used by PlanTeachers when recording insertions.
	values := []pair{
		{"personId", v.PersonID}, {"code", v.Code}, {"nameCn", v.NameCN}, {"nameEn", v.NameEN}, {"age", v.Age},
		{"email", v.Email}, {"telephone", v.Telephone}, {"mobile", v.Mobile}, {"address", v.Address},
		{"postcode", v.Postcode}, {"qq", v.QQ}, {"wechat", v.Wechat}, {"departmentCode", v.DepartmentCode},
	}
	fields := make([]pair, 1, 1+len(v.digestOrder))
	fields[0] = pair{"jwId", v.JwID}
	for _, idx := range v.digestOrder {
		fields = append(fields, values[idx])
	}
	return objectKey(fields...)
}

func titleLine(v TeacherTitle) json.RawMessage {
	return objectKey(pair{"jwId", v.JwID}, pair{"nameCn", v.NameCN}, pair{"nameEn", v.NameEN}, pair{"code", v.Code}, pair{"enabled", v.Enabled})
}
func lessonTypeLine(v TeacherLessonType) json.RawMessage {
	return objectKey(pair{"jwId", v.JwID}, pair{"nameCn", v.NameCN}, pair{"nameEn", v.NameEN}, pair{"code", v.Code}, pair{"role", v.Role}, pair{"enabled", v.Enabled})
}
func examBatchLine(v ExamBatch) json.RawMessage {
	return objectKey(pair{"jwId", v.JwID}, pair{"nameCn", v.NameCN})
}

func optionalRows[T any](s []T) any {
	if s == nil {
		return nil
	}
	return s
}

func sectionLine(v SectionBuild, columns []string) json.RawMessage {
	// Preserve SQLite column order, including nulls. JSON object ordering for
	// these source rows cannot be recovered from Go's map iteration.
	var params []profileObject
	for _, row := range v.ScheduleJsonParams {
		fields := make(profileObject, 0, len(columns))
		for _, column := range columns {
			fields = append(fields, pair{column, row[column]})
		}
		params = append(params, fields)
	}
	return objectKey(
		pair{"jwId", v.JwID}, pair{"code", v.Code}, pair{"bizTypeId", v.BizTypeId},
		pair{"credits", digestPeriods(v.Credits)}, pair{"period", v.Period}, pair{"requiredWeeks", v.RequiredWeeks},
		pair{"catalogAdminClasses", v.CatalogAdminClasses}, pair{"periodsPerWeek", digestPeriods(v.PeriodsPerWeek)},
		pair{"timesPerWeek", v.TimesPerWeek}, pair{"stdCount", v.StdCount}, pair{"limitCount", v.LimitCount},
		pair{"graduateAndPostgraduate", v.GraduateAndPostgraduate}, pair{"dateTimePlaceText", v.DateTimePlaceText},
		pair{"dateTimePlacePersonText", optionalRows(v.DateTimePlacePersonText)}, pair{"actualPeriods", digestPeriods(v.ActualPeriods)},
		pair{"theoryPeriods", digestPeriods(v.TheoryPeriods)}, pair{"practicePeriods", digestPeriods(v.PracticePeriods)},
		pair{"experimentPeriods", digestPeriods(v.ExperimentPeriods)}, pair{"machinePeriods", digestPeriods(v.MachinePeriods)},
		pair{"designPeriods", digestPeriods(v.DesignPeriods)}, pair{"testPeriods", digestPeriods(v.TestPeriods)},
		pair{"scheduleState", v.ScheduleState}, pair{"suggestScheduleWeeks", optionalRows(v.SuggestScheduleWeeks)},
		pair{"suggestScheduleWeekInfo", v.SuggestScheduleWeekInfo}, pair{"scheduleJsonParams", optionalRows(params)},
		pair{"selectedStdCount", v.SelectedStdCount}, pair{"remark", v.Remark}, pair{"scheduleRemark", v.ScheduleRemark},
		pair{"courseJwId", v.CourseJwID}, pair{"semesterCode", v.SemesterJwID}, pair{"campusId", v.CampusJwID},
		pair{"examModeName", v.ExamModeName}, pair{"openDepartmentCode", v.OpenDepartmentCode},
		pair{"teachLanguageName", v.TeachLanguageName}, pair{"roomTypeId", v.RoomTypeJwID},
	)
}
func scheduleGroupLine(v ScheduleGroup) json.RawMessage {
	return objectKey(pair{"jwId", v.JwID}, pair{"lessonJwId", v.SectionJwID}, pair{"no", v.No}, pair{"limitCount", v.LimitCount}, pair{"stdCount", v.StdCount}, pair{"actualPeriods", v.ActualPeriods}, pair{"isDefault", v.IsDefault})
}

func sectionTeacherLine(v SectionTeacherPair) json.RawMessage {
	return objectKey(pair{"sectionJwId", v.SectionJwID}, pair{"teacherJwId", v.TeacherJwID})
}
func assignmentLine(v TeacherAssignmentBuild) json.RawMessage {
	return objectKey(
		pair{"sectionJwId", v.SectionJwID}, pair{"teacherJwId", v.TeacherJwID}, pair{"code", v.Code}, pair{"nameCn", v.NameCN},
		pair{"departmentCode", v.DepartmentCode}, pair{"role", v.Role}, pair{"period", digestPeriods(v.Period)},
		pair{"weekIndices", v.WeekIndices}, pair{"weekIndicesMsg", v.WeekIndicesMsg},
		pair{"teacherLessonTypeId", v.LessonTypeJwID}, pair{"teacherTitleJwId", v.TitleJwID},
	)
}
func classLine(v AdminClassSectionPair) json.RawMessage {
	return objectKey(pair{"adminClassJwId", v.AdminClassJwID}, pair{"sectionJwId", v.SectionJwID})
}
func examLine(v ExamBuild) json.RawMessage {
	type wireRoom struct {
		Room  string `json:"room"`
		Count int64  `json:"count"`
	}
	rooms := make([]wireRoom, len(v.Rooms))
	for i, r := range v.Rooms {
		rooms[i] = wireRoom{r.Room, r.Count}
	}
	return objectKey(
		pair{"jwId", v.JwID}, pair{"examType", v.ExamType}, pair{"startTime", v.StartTime}, pair{"endTime", v.EndTime},
		pair{"examDate", wireTime(v.ExamDate)}, pair{"examTakeCount", v.ExamTakeCount}, pair{"examMode", v.ExamMode},
		pair{"grades", v.Grades}, pair{"adminClassNames", v.AdminClassNames}, pair{"monitors", v.Monitors},
		pair{"examBatchJwId", v.ExamBatchJwID}, pair{"sectionJwId", v.SectionJwID}, pair{"rooms", rooms},
	)
}
