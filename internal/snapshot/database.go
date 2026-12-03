package snapshot

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Row map[string]any
type Database struct{ db *gorm.DB }

func OpenDatabase(path string) (*Database, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro&_query_only=1"}
	db, err := gorm.Open(sqlite.Open(uri.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	return &Database{db}, nil
}
func (d *Database) Close() error {
	pool, err := d.db.DB()
	if err != nil {
		return err
	}
	return pool.Close()
}

func (d *Database) HasTable(ctx context.Context, table string) (bool, error) {
	if !identifier.MatchString(table) {
		return false, errors.New("invalid snapshot table")
	}
	var count int64
	err := d.db.WithContext(ctx).Table("sqlite_master").Where("type = ? AND name = ?", "table", table).Count(&count).Error
	return count > 0, err
}

func (d *Database) RowCount(ctx context.Context, table string) (int64, error) {
	if !identifier.MatchString(table) {
		return 0, errors.New("invalid snapshot table")
	}
	var count int64
	err := d.db.WithContext(ctx).Table(table).Count(&count).Error
	return count, err
}

// Each streams one row at a time. No table-sized cache survives a phase.
// Callbacks must not start another query on this single-connection database.
func (d *Database) Each(ctx context.Context, table string, visit func(Row) error) error {
	if !identifier.MatchString(table) {
		return errors.New("invalid snapshot table")
	}
	return eachQuery(ctx, d.db.WithContext(ctx).Table(table), visit)
}
func eachQuery(ctx context.Context, query *gorm.DB, visit func(Row) error) error {
	rows, err := query.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		if err = ctx.Err(); err != nil {
			return err
		}
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err = rows.Scan(pointers...); err != nil {
			return err
		}
		row := Row{}
		for i, name := range columns {
			row[name] = values[i]
		}
		if err = visit(row); err != nil {
			return err
		}
	}
	return rows.Err()
}
func (d *Database) Metadata(ctx context.Context) (map[string]string, error) {
	result := map[string]string{}
	err := d.Each(ctx, "metadata", func(row Row) error {
		key, ok := row["key"].(string)
		if !ok {
			return errors.New("invalid metadata key")
		}
		value, ok := row["value"].(string)
		if !ok {
			return errors.New("invalid metadata value")
		}
		result[key] = value
		return nil
	})
	return result, err
}

// Semesters returns the bounded join scopes used by normalized snapshot tables.
func (d *Database) Semesters(ctx context.Context, table string) ([]int64, error) {
	if !identifier.MatchString(table) {
		return nil, errors.New("invalid snapshot table")
	}
	var result []int64
	err := d.db.WithContext(ctx).Table(table).Distinct("COALESCE(CAST(semester_id AS INTEGER), 0)").Pluck("COALESCE(CAST(semester_id AS INTEGER), 0)", &result).Error
	return result, err
}
func (d *Database) EachSemester(ctx context.Context, table string, semester int64, visit func(Row) error) error {
	if !identifier.MatchString(table) {
		return errors.New("invalid snapshot table")
	}
	return eachQuery(ctx, d.db.WithContext(ctx).Table(table).Where("COALESCE(CAST(semester_id AS INTEGER), 0) = ?", semester).Order("store_id"), visit)
}
