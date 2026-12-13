package importer

import (
	"encoding/json"
	"math"
)

// Field order is part of the persisted digest. Keep this wire record separate
// from the database model: source IDs, omitted values and conflicts all matter.
type scheduleDigest struct {
	Periods       *float64                `json:"periods,omitempty"`
	Date          string                  `json:"date,omitempty"`
	DateText      string                  `json:"dateStr,omitempty"`
	Weekday       int64                   `json:"weekday"`
	StartTime     int64                   `json:"startTime"`
	EndTime       int64                   `json:"endTime"`
	Experiment    *string                 `json:"experiment,omitempty"`
	CustomPlace   *string                 `json:"customPlace,omitempty"`
	LessonType    *string                 `json:"lessonType,omitempty"`
	WeekIndex     int64                   `json:"weekIndex"`
	ExerciseClass any                     `json:"exerciseClass,omitempty"`
	StartUnit     int64                   `json:"startUnit"`
	EndUnit       int64                   `json:"endUnit"`
	RoomJwID      *int64                  `json:"roomJwId,omitempty"`
	SectionJwID   int64                   `json:"lessonJwId"`
	GroupJwID     int64                   `json:"scheduleGroupJwId"`
	Teachers      []scheduleDigestTeacher `json:"teacherParticipations"`
}

type scheduleDigestTeacher struct {
	TeacherJwID   int64    `json:"teacherJwId"`
	Periods       *float64 `json:"periods,omitempty"`
	ExerciseClass *bool    `json:"exerciseClass,omitempty"`
}

func digestPeriods(value *float64) *float64 {
	// JSON.stringify serializes negative zero as zero.
	if value != nil && *value == 0 && math.Signbit(*value) {
		return new(float64)
	}
	return value
}

// DigestLine returns the JSON schedule line used by the semester import group.
// The group writer sorts whole lines by UTF-16 and supplies the newline.
func (b *ScheduleBuild) DigestLine() (string, error) {
	return new(scheduleDigest).line(b)
}

func (row *scheduleDigest) line(b *ScheduleBuild) (string, error) {
	// Reuse the participant storage, but reset every optional field and
	// preserve [] (never null) for a slot with no participants.
	teachers := row.Teachers
	if teachers == nil || cap(teachers) < len(b.Teachers) {
		teachers = make([]scheduleDigestTeacher, len(b.Teachers))
	}
	*row = scheduleDigest{
		Periods: digestPeriods(b.SourcePeriods), DateText: b.DateText, Weekday: b.Weekday,
		StartTime: b.StartTime, EndTime: b.EndTime, Experiment: b.Experiment,
		CustomPlace: b.CustomPlace, LessonType: b.LessonType, WeekIndex: b.WeekIndex,
		StartUnit: b.StartUnit, EndUnit: b.EndUnit, RoomJwID: b.RoomJwID,
		SectionJwID: b.SectionJwID, GroupJwID: b.GroupJwID,
		Teachers: teachers[:len(b.Teachers)],
	}
	if b.Date != nil {
		row.Date = b.Date.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	if b.ExerciseConflict {
		row.ExerciseClass = json.RawMessage("null")
	} else if b.ExerciseClass != nil {
		row.ExerciseClass = *b.ExerciseClass
	}
	for i, teacher := range b.Teachers {
		row.Teachers[i] = scheduleDigestTeacher{
			TeacherJwID: teacher.TeacherJwID, Periods: digestPeriods(teacher.Periods), ExerciseClass: teacher.ExerciseClass,
		}
	}
	return encodeProfileJSON(row)
}
