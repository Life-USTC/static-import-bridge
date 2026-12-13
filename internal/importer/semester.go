package importer

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Semester struct {
	ID        int64      `gorm:"column:id;primaryKey"`
	JwID      int64      `gorm:"column:jwId"`
	NameCN    string     `gorm:"column:nameCn"`
	Code      string     `gorm:"column:code"`
	StartDate *time.Time `gorm:"column:startDate"`
	EndDate   *time.Time `gorm:"column:endDate"`
}

func (Semester) TableName() string { return "Semester" }

func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func integer(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v >= math.MaxInt64 || v < math.MinInt64 {
			return 0, false
		}
		return int64(v), true
	case string:
		v = strings.TrimSpace(v)
		if v == "" {
			return 0, false
		}
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n, true
		}
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, false
		}
		return integer(n)
	}
	return 0, false
}
func date(value any) *time.Time {
	str := text(value)
	if str == "" {
		return nil
	}
	// Most schedule rows carry a date without a time or offset.
	for _, layout := range []string{time.DateOnly, time.RFC3339Nano, time.DateTime} {
		if parsed, err := time.Parse(layout, str); err == nil {
			return &parsed
		}
	}
	return nil
}
func LoadSemesters(ctx context.Context, source *snapshot.Database) ([]Semester, error) {
	result := []Semester{}
	err := source.Each(ctx, "catalog_teach_semester_list", func(row snapshot.Row) error {
		id, ok := integer(row["id"])
		name, code := text(row["nameZh"]), text(row["code"])
		if !ok || name == "" || code == "" {
			return nil
		}
		result = append(result, Semester{JwID: id, NameCN: name, Code: code, StartDate: date(row["start"]), EndDate: date(row["end"])})
		return nil
	})
	return result, err
}
func UpsertSemesters(tx *gorm.DB, semesters []Semester) (map[int64]int64, error) {
	ids := map[int64]int64{}
	// Keep binds and returned rows bounded; the caller owns the transaction.
	for start := 0; start < len(semesters); start += 500 {
		batch := append([]Semester(nil), semesters[start:min(start+500, len(semesters))]...)
		keys := make([]int64, len(batch))
		for i := range batch {
			keys[i] = batch[i].JwID
			batch[i].ID = 0
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "jwId"}}, DoUpdates: clause.AssignmentColumns([]string{"nameCn", "code", "startDate", "endDate"}), Where: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: `ROW("Semester"."nameCn", "Semester"."code", "Semester"."startDate", "Semester"."endDate") IS DISTINCT FROM ROW(EXCLUDED."nameCn", EXCLUDED."code", EXCLUDED."startDate", EXCLUDED."endDate")`}}}}, clause.Returning{}).Create(&batch).Error; err != nil {
			return nil, err
		}
		for _, row := range batch {
			ids[row.JwID] = row.ID
		}
		// Unchanged rows do not appear in RETURNING; load all IDs by key.
		var existing []Semester
		if err := tx.Select("id", "jwId").Where(`"jwId" IN ?`, keys).Find(&existing).Error; err != nil {
			return nil, err
		}
		for _, row := range existing {
			ids[row.JwID] = row.ID
		}

	}
	return ids, nil
}
