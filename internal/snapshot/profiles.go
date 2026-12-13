package snapshot

import (
	"context"
	"slices"
	"strings"
)

// EachSectionProfilePair streams the current primary table in store order
// and looks up its companion by ID. False means the caller must discard the
// partial result. The caller also verifies the pair's identities and rejects
// repeated primary IDs before accepting the result. Both rows are borrowed.
func (d *Database) EachSectionProfilePair(ctx context.Context, tables []string, visit func(Row, Row) error) (bool, error) {
	if len(tables) != 2 {
		return false, nil
	}
	primary, fallback := tables[0], tables[1]
	fields := []string{"id", "code", "courseId", "semester_id", "payload_json"}
	db := d.db.WithContext(ctx)
	var size int64
	for _, table := range []struct{ name, key string }{{primary, "store_id"}, {fallback, "id"}} {
		exists, err := d.HasTable(ctx, table.name)
		if !exists || err != nil {
			return false, err
		}
		columns, err := d.Fields(ctx, table.name)
		if err != nil {
			return false, err
		}
		for _, field := range fields {
			if !slices.Contains(columns, field) {
				return false, nil
			}
		}
		var keys []struct{ Name, Type string }
		if err := db.Table("pragma_table_xinfo(?)", table.name).Select("name, type").Where("pk > 0").Find(&keys).Error; err != nil {
			return false, err
		}
		if len(keys) != 1 || keys[0].Name != table.key || !strings.EqualFold(keys[0].Type, "INTEGER") {
			return false, nil
		}
		// INTEGER PRIMARY KEY DESC and WITHOUT ROWID tables have a
		// separate primary index. Sorting by store_id could change the
		// original scan order on those layouts.
		var separate int64
		if err := db.Table("pragma_index_list(?)", table.name).Where("origin = 'pk'").Count(&separate).Error; err != nil || separate != 0 {
			return false, err
		}
		n, err := d.RowCount(ctx, table.name)
		if err != nil {
			return false, err
		}
		if table.name == primary {
			size = n
		} else if n != size {
			return false, nil
		}
	}
	// Keep missing partners visible. Equal counts and a unique match for
	// every primary row also rule out any fallback-only profiles.
	var columns []string
	for _, name := range fields {
		columns = append(columns, "p."+name, "f."+name+" AS f_"+name)
	}
	query := db.Table(primary + " AS p NOT INDEXED").
		Joins("LEFT JOIN " + fallback + " AS f ON f.id=p.id").
		Select(strings.Join(columns, ", ")).Order("p.store_id")
	var count int64
	other := make(Row, len(fields))
	err := scanQuery(ctx, query, make(Row, len(columns)), func(row Row) error {
		for _, name := range fields {
			other[name] = row["f_"+name]
		}
		count++
		return visit(row, other)
	})
	return err == nil && count == size, err
}
