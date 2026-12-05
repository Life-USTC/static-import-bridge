package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type CourseBuild struct {
	JwID                                                      int64
	Code, NameCN                                              string
	NameEN                                                    *string
	Category, ClassType, Classify, Education, Gradation, Type *string
}
type CourseOccurrence struct {
	Semester int64
	Course   CourseBuild
}

func metadataKey(c CourseBuild) []uint16 {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode([]any{c.NameCN, c.NameEN, c.Category, c.ClassType, c.Classify, c.Education, c.Gradation, c.Type})
	// JSON.stringify leaves these separators literal, and compares UTF-16 units.
	key := strings.TrimSuffix(out.String(), "\n")
	key = strings.ReplaceAll(key, `\u2028`, "\u2028")
	key = strings.ReplaceAll(key, `\u2029`, "\u2029")
	return utf16.Encode([]rune(key))
}
func SelectLatestCourses(occurrences []CourseOccurrence) ([]CourseBuild, error) {
	byID := map[int64]CourseOccurrence{}
	byCode := map[string]int64{}
	for _, item := range occurrences {
		c := item.Course
		if owner, ok := byCode[c.Code]; ok && owner != c.JwID {
			return nil, fmt.Errorf("course code %s has multiple identities", c.Code)
		}
		byCode[c.Code] = c.JwID
		old, exists := byID[c.JwID]
		if exists && old.Course.Code != c.Code {
			return nil, fmt.Errorf("course %d has conflicting codes", c.JwID)
		}
		if !exists || item.Semester > old.Semester || (item.Semester == old.Semester && slices.Compare(metadataKey(c), metadataKey(old.Course)) > 0) {
			byID[c.JwID] = item
		}
	}
	ids := make([]int64, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	result := make([]CourseBuild, 0, len(ids))
	for _, id := range ids {
		result = append(result, byID[id].Course)
	}
	return result, nil
}
func LoadCourses(ctx context.Context, source *snapshot.Database) ([]CourseBuild, map[int64]int64, error) {
	const prefix = "catalog_teach_lesson_list_for_teach"
	children := map[string]map[int64]snapshot.Row{}
	for _, suffix := range []string{"course", "courseCategory", "classType", "courseClassify", "education", "courseGradation", "courseType"} {
		rows := map[int64]snapshot.Row{}
		err := source.Each(ctx, prefix+"_"+suffix, func(row snapshot.Row) error {
			if parent, ok := integer(row["parent_store_id"]); ok {
				if _, exists := rows[parent]; !exists {
					rows[parent] = row
				}
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		children[suffix] = rows
	}
	occurrences := []CourseOccurrence{}
	parents := map[int64]int64{}
	err := source.Each(ctx, prefix, func(row snapshot.Row) error {
		parent, ok := integer(row["store_id"])
		if !ok {
			return nil
		}
		course := children["course"][parent]
		id, ok := integer(course["id"])
		name := text(course["cn"])
		if !ok || name == "" {
			return nil
		}
		lookup := func(suffix string) *string { return optionalText(children[suffix][parent]["cn"]) }
		build := CourseBuild{JwID: id, Code: text(course["code"]), NameCN: name, NameEN: optionalText(course["en"]), Category: lookup("courseCategory"), ClassType: lookup("classType"), Classify: lookup("courseClassify"), Education: lookup("education"), Gradation: lookup("courseGradation"), Type: lookup("courseType")}
		if old, exists := parents[parent]; exists && old != id {
			return fmt.Errorf("lesson parent %d has conflicting course identities", parent)
		}
		parents[parent] = id
		semester, _ := integer(row["semester_id"])
		occurrences = append(occurrences, CourseOccurrence{semester, build})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	courses, err := SelectLatestCourses(occurrences)
	return courses, parents, err
}

type Course struct {
	ID           int64   `gorm:"column:id;primaryKey"`
	JwID         int64   `gorm:"column:jwId"`
	Code         string  `gorm:"column:code"`
	NameCN       string  `gorm:"column:nameCn"`
	NameEN       *string `gorm:"column:nameEn"`
	CategoryID   *int64  `gorm:"column:categoryId"`
	ClassTypeID  *int64  `gorm:"column:classTypeId"`
	ClassifyID   *int64  `gorm:"column:classifyId"`
	EducationID  *int64  `gorm:"column:educationLevelId"`
	GradationID  *int64  `gorm:"column:gradationId"`
	TypeID       *int64  `gorm:"column:typeId"`
	OfficialOnly bool    `gorm:"column:officialCatalogOnly"`
}

func (Course) TableName() string { return "Course" }
func UpsertCourses(tx *gorm.DB, builds []CourseBuild, lookups map[LookupKind]map[string]int64, officialOnly bool) (map[int64]int64, error) {
	ids := map[int64]int64{}
	columns := []string{"code", "nameCn", "nameEn", "categoryId", "classTypeId", "classifyId", "educationLevelId", "gradationId", "typeId", "officialCatalogOnly"}
	quoted, excluded := []string{}, []string{}
	for _, column := range columns {
		quoted = append(quoted, `"Course"."`+column+`"`)
		excluded = append(excluded, `EXCLUDED."`+column+`"`)
	}
	guard := "ROW(" + strings.Join(quoted, ",") + ") IS DISTINCT FROM ROW(" + strings.Join(excluded, ",") + ")"
	if officialOnly {
		guard += ` AND "Course"."officialCatalogOnly" IS TRUE`
	}
	for start := 0; start < len(builds); start += 500 {
		batch := []Course{}
		keys := []int64{}
		for _, build := range builds[start:min(start+500, len(builds))] {
			row := Course{JwID: build.JwID, Code: build.Code, NameCN: build.NameCN, NameEN: build.NameEN, OfficialOnly: officialOnly}
			for _, reference := range []struct {
				kind   LookupKind
				name   *string
				target **int64
			}{
				{CourseCategory, build.Category, &row.CategoryID}, {ClassType, build.ClassType, &row.ClassTypeID}, {CourseClassify, build.Classify, &row.ClassifyID}, {EducationLevel, build.Education, &row.EducationID}, {CourseGradation, build.Gradation, &row.GradationID}, {CourseType, build.Type, &row.TypeID},
			} {
				if reference.name == nil {
					continue
				}
				id, exists := lookups[reference.kind][*reference.name]
				if !exists {
					return nil, fmt.Errorf("missing %s for course %d", reference.kind, build.JwID)
				}
				*reference.target = &id
			}
			batch = append(batch, row)
			keys = append(keys, row.JwID)
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "jwId"}}, DoUpdates: clause.AssignmentColumns(columns), Where: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: guard}}}}).Create(&batch).Error; err != nil {
			return nil, err
		}
		var rows []Course
		if err := tx.Select("id", "jwId").Where(`"jwId" IN ?`, keys).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			ids[row.JwID] = row.ID
		}
	}
	return ids, nil
}
