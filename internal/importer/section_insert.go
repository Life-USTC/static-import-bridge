package importer

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

// Both section writes update the same fields. Keep each PostgreSQL type next
// to its selector so a reordered column cannot pick up a neighbor's value.
type sectionColumn struct {
	name, dataType string
	bind           func([]Section) any
}

func sectionField[T any](name, dataType string, value func(*Section) T) sectionColumn {
	return sectionColumn{name, dataType, func(rows []Section) any { return bindColumn(rows, value) }}
}

var sectionColumns = []sectionColumn{
	sectionField("code", "text", func(s *Section) string { return s.Code }),
	sectionField("bizTypeId", "integer", func(s *Section) *int64 { return s.BizTypeId }),
	sectionField("period", "integer", func(s *Section) *int64 { return s.Period }),
	sectionField("requiredWeeks", "integer", func(s *Section) *int64 { return s.RequiredWeeks }),
	sectionField("timesPerWeek", "integer", func(s *Section) *int64 { return s.TimesPerWeek }),
	sectionField("stdCount", "integer", func(s *Section) *int64 { return s.StdCount }),
	sectionField("limitCount", "integer", func(s *Section) *int64 { return s.LimitCount }),
	sectionField("selectedStdCount", "integer", func(s *Section) *int64 { return s.SelectedStdCount }),
	sectionField("credits", "double precision", func(s *Section) *float64 { return s.Credits }),
	sectionField("periodsPerWeek", "double precision", func(s *Section) *float64 { return s.PeriodsPerWeek }),
	sectionField("actualPeriods", "double precision", func(s *Section) *float64 { return s.ActualPeriods }),
	sectionField("theoryPeriods", "double precision", func(s *Section) *float64 { return s.TheoryPeriods }),
	sectionField("practicePeriods", "double precision", func(s *Section) *float64 { return s.PracticePeriods }),
	sectionField("experimentPeriods", "double precision", func(s *Section) *float64 { return s.ExperimentPeriods }),
	sectionField("machinePeriods", "double precision", func(s *Section) *float64 { return s.MachinePeriods }),
	sectionField("designPeriods", "double precision", func(s *Section) *float64 { return s.DesignPeriods }),
	sectionField("testPeriods", "double precision", func(s *Section) *float64 { return s.TestPeriods }),
	sectionField("dateTimePlaceText", "text", func(s *Section) *string { return s.DateTimePlaceText }),
	sectionField("scheduleState", "text", func(s *Section) *string { return s.ScheduleState }),
	sectionField("suggestScheduleWeekInfo", "text", func(s *Section) *string { return s.SuggestScheduleWeekInfo }),
	sectionField("remark", "text", func(s *Section) *string { return s.Remark }),
	sectionField("scheduleRemark", "text", func(s *Section) *string { return s.ScheduleRemark }),
	sectionField("graduateAndPostgraduate", "boolean", func(s *Section) *bool { return s.GraduateAndPostgraduate }),
	sectionField("catalogAdminClasses", "jsonb", func(s *Section) []CatalogClassName { return s.CatalogAdminClasses }),
	sectionField("dateTimePlacePersonText", "jsonb", func(s *Section) []string { return s.DateTimePlacePersonText }),
	sectionField("suggestScheduleWeeks", "jsonb", func(s *Section) []int64 { return s.SuggestScheduleWeeks }),
	sectionField("scheduleJsonParams", "jsonb", func(s *Section) []snapshot.Row { return s.ScheduleJsonParams }),
	sectionField("courseId", "integer", func(s *Section) int64 { return s.CourseID }),
	sectionField("semesterId", "integer", func(s *Section) *int64 { return s.SemesterID }),
	sectionField("campusId", "integer", func(s *Section) *int64 { return s.CampusID }),
	sectionField("examModeId", "integer", func(s *Section) *int64 { return s.ExamModeID }),
	sectionField("openDepartmentId", "integer", func(s *Section) *int64 { return s.OpenDepartmentID }),
	sectionField("teachLanguageId", "integer", func(s *Section) *int64 { return s.TeachLanguageID }),
	sectionField("roomTypeId", "integer", func(s *Section) *int64 { return s.RoomTypeID }),
}

var sectionUpdateNames, upsertProfiledSQL = sectionStatements()

func sectionStatements() ([]string, string) {
	fields := make([]string, len(sectionColumns))
	params := []string{"?::integer[]"}
	for i, col := range sectionColumns {
		fields[i] = col.name
		params = append(params, "?::"+col.dataType+"[]")
	}
	params = append(params, "?::jsonb[]")
	names := append(slices.Clone(fields), "officialProfile")
	qualify := func(prefix string) string {
		return prefix + `"` + strings.Join(names, `",`+prefix+`"`) + `"`
	}
	updated, incoming := qualify(""), qualify("excluded.")
	columns := `"jwId",` + updated
	sql := `INSERT INTO "Section" (` + columns + `)
		SELECT ` + columns + ` FROM unnest(` + strings.Join(params, ",") + `)
		WITH ORDINALITY AS input(` + columns + `, pos) ORDER BY pos
		ON CONFLICT ("jwId") DO UPDATE SET (` + updated + `) = (` + incoming + `)
		WHERE (` + qualify(`"Section".`) + `) IS DISTINCT FROM (` + incoming + `)
		RETURNING id, "jwId"`
	return fields, sql
}

// Keep the large profile documents in a single typed parameter. The smaller
// batches bound the server's sort while retaining source order for new IDs.
func upsertProfiledSections(tx *gorm.DB, rows []Section, profiles map[int64]*OfficialProfile) (map[int64]int64, error) {
	ids := make(map[int64]int64, len(rows))
	for batch := range slices.Chunk(rows, 250) {
		keys := make([]int64, len(batch))
		documents := make([][]byte, len(batch))
		for i := range batch {
			keys[i] = batch[i].JwID
			data, err := profiles[keys[i]].payloadBytes(nil)
			if err != nil {
				return nil, err
			}
			documents[i] = data
		}
		args := []any{boundColumn[int64]{keys}}
		for _, col := range sectionColumns {
			args = append(args, col.bind(batch))
		}
		args = append(args, boundColumn[[]byte]{documents})
		var saved []struct {
			ID   int64 `gorm:"column:id"`
			JwID int64 `gorm:"column:jwId"`
		}
		// Scan's SQL recorder formats every document even with logs disabled.
		if err := tx.Raw(upsertProfiledSQL, args...).Find(&saved).Error; err != nil {
			return nil, err
		}
		// Unchanged conflicts do not appear in RETURNING. Resolve the complete
		// batch in that case, always matching IDs by the school key.
		if len(saved) != len(batch) {
			if err := tx.Table("Section").Select("id", "jwId").Where(`"jwId" IN ?`, keys).Find(&saved).Error; err != nil {
				return nil, err
			}
		}
		for _, row := range saved {
			ids[row.JwID] = row.ID
		}
		for _, key := range keys {
			if ids[key] <= 0 {
				return nil, fmt.Errorf("section %d did not resolve", key)
			}
		}
	}
	return ids, nil
}
