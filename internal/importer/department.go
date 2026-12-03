package importer

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Department struct {
	ID        int64   `gorm:"column:id;primaryKey"`
	JwID      *int64  `gorm:"column:jwId"`
	Code      string  `gorm:"column:code"`
	NameCN    string  `gorm:"column:nameCn"`
	NameEN    *string `gorm:"column:nameEn"`
	IsCollege *bool   `gorm:"column:isCollege"`
}

func (Department) TableName() string { return "Department" }

type DepartmentPlaceholder struct{ Code, NameCN string }

func optionalText(value any) *string {
	valueText := text(value)
	if valueText == "" {
		return nil
	}
	return &valueText
}
func boolean(value any) *bool {
	var result bool
	switch v := value.(type) {
	case bool:
		result = v
	case int64:
		result = v == 1
	case float64:
		result = v == 1
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true":
			result = true
		case "0", "false":
			result = false
		default:
			return nil
		}
	default:
		return nil
	}
	return &result
}
func FlattenDepartments(roots, children []snapshot.Row) ([]Department, error) {
	grouped := map[int64][]snapshot.Row{}
	for _, row := range children {
		if id, ok := integer(row["parent_store_id"]); ok {
			grouped[id] = append(grouped[id], row)
		}
	}
	result := []Department{}
	seen := map[int64]Department{}
	codes := map[string]int64{}
	var visit func(snapshot.Row) error
	visit = func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		code := text(row["code"])
		name := text(row["nameZh"])
		if name == "" {
			name = text(row["name"])
		}
		if !ok || code == "" || name == "" {
			return nil
		}
		item := Department{JwID: &id, Code: code, NameCN: name, NameEN: optionalText(row["nameEn"]), IsCollege: boolean(row["isCollege"])}
		if old, exists := seen[id]; exists && !reflect.DeepEqual(old, item) {
			return fmt.Errorf("department %d has conflicting metadata", id)
		}
		if owner, exists := codes[code]; exists && owner != id {
			return fmt.Errorf("department code %s has multiple identities", code)
		}
		if _, exists := seen[id]; exists {
			return nil
		}
		seen[id] = item
		codes[code] = id
		result = append(result, item)
		if parent, ok := integer(row["store_id"]); ok {
			for _, child := range grouped[parent] {
				if err := visit(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, row := range roots {
		if err := visit(row); err != nil {
			return nil, err
		}
	}
	return result, nil
}
func LoadDepartments(ctx context.Context, source *snapshot.Database) ([]Department, error) {
	var roots, children []snapshot.Row
	if err := source.Each(ctx, "catalog_teach_department_college_tree", func(row snapshot.Row) error { roots = append(roots, row); return nil }); err != nil {
		return nil, err
	}
	if err := source.Each(ctx, "catalog_teach_department_college_tree_children", func(row snapshot.Row) error { children = append(children, row); return nil }); err != nil {
		return nil, err
	}
	return FlattenDepartments(roots, children)
}

// Caller holds the import advisory lock, including placeholder read/create.
func UpsertDepartments(tx *gorm.DB, items []Department, placeholders []DepartmentPlaceholder) (map[string]int64, error) {
	ids := map[string]int64{}
	for _, item := range items {
		if item.JwID == nil {
			return nil, errors.New("official department requires a JW identity")
		}
		item.ID = 0
		columns := []string{"code", "nameCn"}
		// Prisma omitted undefined optional fields on updates. Preserve that meaning.
		if item.NameEN != nil {
			columns = append(columns, "nameEn")
		}
		if item.IsCollege != nil {
			columns = append(columns, "isCollege")
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "jwId"}}, DoUpdates: clause.AssignmentColumns(columns)}, clause.Returning{}).Create(&item).Error; err != nil {
			return nil, err
		}
		ids[item.Code] = item.ID
	}
	for _, placeholder := range placeholders {
		var item Department
		err := tx.Where(`"code" = ? AND "jwId" IS NULL`, placeholder.Code).First(&item).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			college := false
			item = Department{Code: placeholder.Code, NameCN: placeholder.NameCN, IsCollege: &college}
			err = tx.Create(&item).Error
		}
		if err != nil {
			return nil, err
		}
		ids[placeholder.Code] = item.ID
	}
	return ids, nil
}
