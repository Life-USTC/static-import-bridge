package importer

import (
	"context"
	"fmt"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type ScheduleGroup struct {
	ID            int64   `gorm:"column:id;primaryKey"`
	JwID          int64   `gorm:"column:jwId"`
	No            int64   `gorm:"column:no"`
	LimitCount    int64   `gorm:"column:limitCount"`
	StdCount      int64   `gorm:"column:stdCount"`
	ActualPeriods float64 `gorm:"column:actualPeriods"`
	IsDefault     bool    `gorm:"column:isDefault"`
	SectionID     int64   `gorm:"column:sectionId"`
	SectionJwID   int64   `gorm:"-"`
}

func (ScheduleGroup) TableName() string { return "ScheduleGroup" }

func LoadScheduleGroups(ctx context.Context, source *snapshot.Database, imported map[int64]bool) ([]ScheduleGroup, error) {
	result := make([]ScheduleGroup, 0, len(imported))
	seen := map[int64]bool{}
	err := source.EachBorrowed(ctx, "jw_ws_schedule_table_datum_result_scheduleGroupList", func(row snapshot.Row) error {
		section, ok := integer(row["lessonId"])
		if !ok || !imported[section] {
			return nil
		}
		id, ok := integer(row["id"])
		if !ok {
			return fmt.Errorf("schedule group for section %d has no upstream identity", section)
		}
		if seen[id] {
			return nil
		}
		seen[id] = true
		no, _ := integer(row["no"])
		limit, _ := integer(row["limitCount"])
		count, _ := integer(row["stdCount"])
		periods := 0.0
		if value := floatPointer(row["actualPeriods"]); value != nil {
			periods = *value
		}
		isDefault := boolean(row["default"])
		result = append(result, ScheduleGroup{JwID: id, No: no, LimitCount: limit, StdCount: count, ActualPeriods: periods, IsDefault: isDefault != nil && *isDefault, SectionJwID: section})
		return nil
	})
	return result, err
}

func UpsertScheduleGroups(tx *gorm.DB, builds []ScheduleGroup, sections map[int64]int64) (map[int64]int64, error) {
	rows := append([]ScheduleGroup(nil), builds...)
	for i := range rows {
		id, ok := sections[rows[i].SectionJwID]
		if !ok {
			return nil, fmt.Errorf("unresolved section for schedule group %d", rows[i].JwID)
		}
		rows[i].SectionID = id
	}
	return upsertJWRows(tx, rows, "ScheduleGroup", []string{"no", "limitCount", "stdCount", "actualPeriods", "isDefault", "sectionId"}, func(row ScheduleGroup) int64 { return row.JwID })
}
