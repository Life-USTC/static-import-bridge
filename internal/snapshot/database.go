package snapshot

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type Row map[string]any
type Database struct {
	db   *gorm.DB
	path string
}

func OpenDatabase(path string) (*Database, error) {
	return openDatabase(path, "mode=ro&_query_only=1")
}

// OpenImmutableDatabase opens a verified snapshot whose bytes will remain
// fixed for the duration of the inspection.
func OpenImmutableDatabase(path string) (*Database, error) {
	return openDatabase(path, "mode=ro&_query_only=1&immutable=1")
}

func openDatabase(path, options string) (*Database, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uri := url.URL{Scheme: "file", Path: absolute, RawQuery: options}
	db, err := gorm.Open(sqlite.Open(uri.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	return &Database{db: db, path: absolute}, nil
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

// Fields returns the columns exposed by SELECT * in SQLite declaration
// order. Hidden virtual-table columns are excluded, generated columns remain.
func (d *Database) Fields(ctx context.Context, table string) ([]string, error) {
	if !identifier.MatchString(table) {
		return nil, errors.New("invalid snapshot table")
	}
	var names []string
	err := d.db.WithContext(ctx).Table("pragma_table_xinfo(?)", table).
		Where("hidden <> 1").Order("cid").Pluck("name", &names).Error
	if err == nil && len(names) == 0 {
		err = errors.New("snapshot table has no visible fields")
	}
	return names, err
}

// Each streams one row at a time. No table-sized cache survives a phase.
// Callbacks must not start another query on this single-connection database.
func (d *Database) Each(ctx context.Context, table string, visit func(Row) error) error {
	return d.each(ctx, table, nil, visit)
}

// EachBorrowed reuses the row map for the next scan. Visitors can keep
// individual values but must not retain or modify the map.
func (d *Database) EachBorrowed(ctx context.Context, table string, visit func(Row) error) error {
	return d.each(ctx, table, make(Row), visit)
}

// EachColumns borrows a row containing just the requested columns. An
// absent column has the same nil value as a missing key in EachBorrowed.
func (d *Database) EachColumns(ctx context.Context, table string, columns []string, visit func(Row) error) error {
	if len(columns) == 0 {
		return errors.New("no snapshot fields requested")
	}
	fields, err := d.Fields(ctx, table)
	if err != nil {
		return err
	}
	projection := make([]string, len(columns))
	for i, column := range columns {
		if !identifier.MatchString(column) {
			return errors.New("invalid snapshot field")
		}
		name := d.db.Statement.Quote(column)
		if !slices.Contains(fields, column) {
			name = "NULL AS " + name
		}
		projection[i] = name
	}
	// A covering index on the narrow projection can change source order.
	query := d.db.WithContext(ctx).Table(d.db.Statement.Quote(table) + " NOT INDEXED").
		Select(strings.Join(projection, ","))
	return scanQuery(ctx, query, make(Row, len(columns)), visit)
}

func (d *Database) each(ctx context.Context, table string, reuse Row, visit func(Row) error) error {
	if !identifier.MatchString(table) {
		return errors.New("invalid snapshot table")
	}
	return scanQuery(ctx, d.db.WithContext(ctx).Table(table), reuse, visit)
}

// EachChildValue streams a single field alongside its parent without keeping
// a map for each child. Sparse tables can have parent rows but no value column.
func (d *Database) EachChildValue(ctx context.Context, table, field string, visit func(parent, value any)) error {
	if !identifier.MatchString(field) {
		return errors.New("invalid snapshot field")
	}
	fields, err := d.Fields(ctx, table)
	if err != nil {
		return err
	}
	if !slices.Contains(fields, "parent_store_id") {
		return nil
	}
	projection := "parent_store_id, NULL"
	if slices.Contains(fields, field) {
		projection = "parent_store_id, " + d.db.Statement.Quote(field)
	}
	// A covering index on the projected pair can reverse duplicate children.
	// Follow the original table scan for both first-child and list semantics.
	rows, err := d.db.WithContext(ctx).Table(d.db.Statement.Quote(table) + " NOT INDEXED").Select(projection).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	var parent, value any
	for rows.Next() {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = rows.Scan(&parent, &value); err != nil {
			return err
		}
		visit(parent, value)
	}
	return rows.Err()
}

func eachQuery(ctx context.Context, query *gorm.DB, visit func(Row) error) error {
	return scanQuery(ctx, query, nil, visit)
}

// A supplied row is borrowed for the callback and reused on the next scan.
// The projection stays fixed for the lifetime of this result set.
func scanQuery(ctx context.Context, query *gorm.DB, reuse Row, visit func(Row) error) error {
	rows, err := query.Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	values := make([]any, len(columns))
	pointers := make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	for rows.Next() {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = rows.Scan(pointers...); err != nil {
			return err
		}
		row := reuse
		if row == nil {
			row = make(Row, len(columns))
		}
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
