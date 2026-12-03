package importer

import (
	"context"
	"fmt"
	"slices"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type TeacherTitle struct {
	ID      int64   `gorm:"column:id;primaryKey"`
	JwID    int64   `gorm:"column:jwId"`
	NameCN  string  `gorm:"column:nameCn"`
	NameEN  *string `gorm:"column:nameEn"`
	Code    string  `gorm:"column:code"`
	Enabled *bool   `gorm:"column:enabled"`
}

func (TeacherTitle) TableName() string { return "TeacherTitle" }

type TeacherLessonType struct {
	ID      int64   `gorm:"column:id;primaryKey"`
	JwID    int64   `gorm:"column:jwId"`
	NameCN  string  `gorm:"column:nameCn"`
	NameEN  *string `gorm:"column:nameEn"`
	Code    string  `gorm:"column:code"`
	Role    *string `gorm:"column:role"`
	Enabled *bool   `gorm:"column:enabled"`
}

func (TeacherLessonType) TableName() string { return "TeacherLessonType" }

type ExamBatch struct {
	ID     int64  `gorm:"column:id;primaryKey"`
	JwID   int64  `gorm:"column:jwId"`
	NameCN string `gorm:"column:nameCn"`
}

func (ExamBatch) TableName() string { return "ExamBatch" }

type ExamBatchOccurrence struct {
	Semester int64
	Batch    ExamBatch
}

func SelectLatestExamBatches(items []ExamBatchOccurrence) ([]ExamBatch, error) {
	selected := map[int64]ExamBatchOccurrence{}
	for _, item := range items {
		old, exists := selected[item.Batch.JwID]
		if exists && old.Semester == item.Semester && old.Batch.NameCN != item.Batch.NameCN {
			return nil, fmt.Errorf("exam batch %d has conflicting semester metadata", item.Batch.JwID)
		}
		if !exists || item.Semester > old.Semester {
			selected[item.Batch.JwID] = item
		}
	}
	keys := []int64{}
	for key := range selected {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	result := make([]ExamBatch, 0, len(keys))
	for _, key := range keys {
		result = append(result, selected[key].Batch)
	}
	return result, nil
}

type TeachingLookups struct {
	Titles      []TeacherTitle
	LessonTypes []TeacherLessonType
	ExamBatches []ExamBatch
}

func LoadTeachingLookups(ctx context.Context, source *snapshot.Database) (TeachingLookups, error) {
	var result TeachingLookups
	const prefix = "jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList_"
	seen := map[int64]bool{}
	err := source.Each(ctx, prefix+"title", func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		name, code := text(row["nameZh"]), text(row["code"])
		if !ok || name == "" || code == "" || seen[id] {
			return nil
		}
		seen[id] = true
		result.Titles = append(result.Titles, TeacherTitle{JwID: id, NameCN: name, NameEN: optionalText(row["nameEn"]), Code: code, Enabled: boolean(row["enabled"])})
		return nil
	})
	if err != nil {
		return result, err
	}
	seen = map[int64]bool{}
	err = source.Each(ctx, prefix+"teacherLessonType", func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		name, code := text(row["nameZh"]), text(row["code"])
		if !ok || name == "" || code == "" || seen[id] {
			return nil
		}
		seen[id] = true
		result.LessonTypes = append(result.LessonTypes, TeacherLessonType{JwID: id, NameCN: name, NameEN: optionalText(row["nameEn"]), Code: code, Role: optionalText(row["role"]), Enabled: boolean(row["enabled"])})
		return nil
	})
	if err != nil {
		return result, err
	}
	occurrences := []ExamBatchOccurrence{}
	err = source.Each(ctx, "catalog_teach_exam_list_examBatch", func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		name := text(row["name"])
		if !ok || name == "" {
			return nil
		}
		semester, _ := integer(row["semester_id"])
		occurrences = append(occurrences, ExamBatchOccurrence{semester, ExamBatch{JwID: id, NameCN: name}})
		return nil
	})
	if err != nil {
		return result, err
	}
	result.ExamBatches, err = SelectLatestExamBatches(occurrences)
	return result, err
}
func UpsertTeacherTitles(tx *gorm.DB, items []TeacherTitle) (map[int64]int64, error) {
	return upsertTeachingRows(tx, items, "TeacherTitle", []string{"nameCn", "nameEn", "code", "enabled"}, func(row TeacherTitle) int64 { return row.JwID })
}
func UpsertTeacherLessonTypes(tx *gorm.DB, items []TeacherLessonType) (map[int64]int64, error) {
	return upsertTeachingRows(tx, items, "TeacherLessonType", []string{"nameCn", "nameEn", "code", "role", "enabled"}, func(row TeacherLessonType) int64 { return row.JwID })
}
func UpsertExamBatches(tx *gorm.DB, items []ExamBatch) (map[int64]int64, error) {
	return upsertTeachingRows(tx, items, "ExamBatch", []string{"nameCn"}, func(row ExamBatch) int64 { return row.JwID })
}

// Only the typed entry points above choose tables/columns. Unchanged rows are
// not rewritten; a separate bounded query returns both changed and existing IDs.
func upsertTeachingRows[T any](tx *gorm.DB, items []T, table string, columns []string, key func(T) int64) (map[int64]int64, error) {
	ids := map[int64]int64{}
	changed := []clause.Expression{}
	for _, column := range columns {
		changed = append(changed, clause.Expr{SQL: "? IS DISTINCT FROM ?", Vars: []any{clause.Column{Table: table, Name: column}, clause.Column{Table: "excluded", Name: column}}})
	}
	for start := 0; start < len(items); start += 500 {
		batch := append([]T(nil), items[start:min(start+500, len(items))]...)
		keys := make([]int64, len(batch))
		for i, item := range batch {
			keys[i] = key(item)
		}
		if err := tx.Table(table).Omit("id").Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "jwId"}}, DoUpdates: clause.AssignmentColumns(columns), Where: clause.Where{Exprs: []clause.Expression{clause.Or(changed...)}}}).Create(&batch).Error; err != nil {
			return nil, err
		}
		var rows []struct {
			ID   int64 `gorm:"column:id"`
			JwID int64 `gorm:"column:jwId"`
		}
		if err := tx.Table(table).Select("id", "jwId").Where(`"jwId" IN ?`, keys).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			ids[row.JwID] = row.ID
		}
	}
	return ids, nil
}
