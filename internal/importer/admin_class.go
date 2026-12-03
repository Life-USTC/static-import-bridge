package importer

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type AdminClass struct {
	ID        int64   `gorm:"column:id;primaryKey"`
	JwID      int64   `gorm:"column:jwId"`
	Code      *string `gorm:"column:code"`
	Grade     *string `gorm:"column:grade"`
	NameCN    string  `gorm:"column:nameCn"`
	NameEN    *string `gorm:"column:nameEn"`
	StdCount  *int64  `gorm:"column:stdCount"`
	PlanCount *int64  `gorm:"column:planCount"`
	Enabled   *bool   `gorm:"column:enabled"`
	AbbrZH    *string `gorm:"column:abbrZh"`
	AbbrEN    *string `gorm:"column:abbrEn"`
}

func (AdminClass) TableName() string { return "AdminClass" }
func (a AdminClass) key() json.RawMessage {
	return objectKey(pair{"jwId", a.JwID}, pair{"code", a.Code}, pair{"grade", a.Grade}, pair{"nameCn", a.NameCN}, pair{"nameEn", a.NameEN}, pair{"stdCount", a.StdCount}, pair{"planCount", a.PlanCount}, pair{"enabled", a.Enabled}, pair{"abbrZh", a.AbbrZH}, pair{"abbrEn", a.AbbrEN})
}
func LoadAdminClasses(ctx context.Context, source *snapshot.Database) ([]AdminClass, error) {
	type occurrence struct {
		semester int64
		item     AdminClass
	}
	selected := map[int64]occurrence{}
	err := source.Each(ctx, "jw_ws_schedule_table_datum_result_lessonList_adminclasses", func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		semester, hasSemester := integer(row["semester_id"])
		name := text(row["nameZh"])
		if !ok || !hasSemester || name == "" {
			return nil
		}
		item := AdminClass{JwID: id, Code: optionalText(row["code"]), Grade: optionalText(row["grade"]), NameCN: name, NameEN: optionalText(row["nameEn"]), StdCount: intPointer(row["stdCount"]), PlanCount: intPointer(row["planCount"]), Enabled: boolean(row["enabled"]), AbbrZH: optionalText(row["abbrZh"]), AbbrEN: optionalText(row["abbrEn"])}
		old, exists := selected[id]
		if exists && old.item.Code != nil && item.Code != nil && *old.item.Code != *item.Code {
			return fmt.Errorf("admin class %d has conflicting codes", id)
		}
		if !exists || newer(semester, item.key(), old.semester, old.item.key()) {
			selected[id] = occurrence{semester, item}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	result := make([]AdminClass, 0, len(selected))
	for _, id := range sortedKeys(selected) {
		result = append(result, selected[id].item)
	}
	return result, nil
}
func UpsertAdminClasses(tx *gorm.DB, items []AdminClass) (map[int64]int64, error) {
	return upsertJWRows(tx, items, "AdminClass", []string{"code", "grade", "nameCn", "nameEn", "stdCount", "planCount", "enabled", "abbrZh", "abbrEn"}, func(row AdminClass) int64 { return row.JwID })
}
