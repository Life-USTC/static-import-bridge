package importer

import (
	"context"
	"errors"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type LookupKind string

const (
	CourseCategory  LookupKind = "CourseCategory"
	CourseClassify  LookupKind = "CourseClassify"
	CourseGradation LookupKind = "CourseGradation"
	CourseType      LookupKind = "CourseType"
	EducationLevel  LookupKind = "EducationLevel"
	ClassType       LookupKind = "ClassType"
	ExamMode        LookupKind = "ExamMode"
	TeachLanguage   LookupKind = "TeachLanguage"
)

var lookupSources = map[LookupKind]string{
	CourseCategory: "courseCategory", CourseClassify: "courseClassify", CourseGradation: "courseGradation", CourseType: "courseType", EducationLevel: "education", ClassType: "classType", ExamMode: "examMode", TeachLanguage: "teachLang",
}

type Lookup struct {
	ID     int64   `gorm:"column:id;primaryKey"`
	NameCN string  `gorm:"column:nameCn"`
	NameEN *string `gorm:"column:nameEn"`
}

func LoadLookups(ctx context.Context, source *snapshot.Database, kind LookupKind) ([]Lookup, error) {
	suffix, ok := lookupSources[kind]
	if !ok {
		return nil, errors.New("unknown catalog lookup")
	}
	items := []Lookup{}
	positions := map[string]int{}
	err := source.Each(ctx, "catalog_teach_lesson_list_for_teach_"+suffix, func(row snapshot.Row) error {
		name := text(row["cn"])
		if name == "" {
			return nil
		}
		english := optionalText(row["en"])
		if index, exists := positions[name]; exists {
			if items[index].NameEN == nil && english != nil {
				items[index].NameEN = english
			}
			return nil
		}
		positions[name] = len(items)
		items = append(items, Lookup{NameCN: name, NameEN: english})
		return nil
	})
	return items, err
}

// fallback names from official course profiles must never erase known labels.
func UpsertLookups(tx *gorm.DB, kind LookupKind, items []Lookup, fallback []string) (map[string]int64, error) {
	if _, ok := lookupSources[kind]; !ok {
		return nil, errors.New("unknown catalog lookup")
	}
	ids := map[string]int64{}
	write := func(records []Lookup, ignore bool) error {
		for start := 0; start < len(records); start += 500 {
			batch := append([]Lookup(nil), records[start:min(start+500, len(records))]...)
			names := make([]string, len(batch))
			for i := range batch {
				names[i] = batch[i].NameCN
				batch[i].ID = 0
			}
			conflict := clause.OnConflict{Columns: []clause.Column{{Name: "nameCn"}}, DoNothing: ignore}
			if !ignore {
				conflict.DoUpdates = clause.AssignmentColumns([]string{"nameEn"})
				conflict.Where = clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: `"` + string(kind) + `"."nameEn" IS DISTINCT FROM EXCLUDED."nameEn"`}}}
			}
			if err := tx.Table(string(kind)).Clauses(conflict).Create(&batch).Error; err != nil {
				return err
			}
			var rows []Lookup
			if err := tx.Table(string(kind)).Select("id", "nameCn").Where(`"nameCn" IN ?`, names).Find(&rows).Error; err != nil {
				return err
			}
			for _, row := range rows {
				ids[row.NameCN] = row.ID
			}
		}
		return nil
	}
	if err := write(items, false); err != nil {
		return nil, err
	}
	missing := []Lookup{}
	seen := map[string]bool{}
	for _, name := range fallback {
		if _, exists := ids[name]; !exists && !seen[name] {
			missing = append(missing, Lookup{NameCN: name})
			seen[name] = true
		}
	}
	if err := write(missing, true); err != nil {
		return nil, err
	}
	return ids, nil
}
