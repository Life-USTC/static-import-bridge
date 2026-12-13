package snapshot

import (
	"context"
	"slices"
	"strings"

	"gorm.io/gorm"
)

// In current archives each child has the same store ID as its parent.
// Prove uniqueness, matching integer affinity and alignment before using
// SQLite's primary-key lookup instead of grouping the entire child table.
func alignedRoomChildren(db *gorm.DB, table string) (bool, error) {
	var keys []struct {
		Name, Type string
		PK         int
	}
	err := db.Table("pragma_table_xinfo(?)", table).Select("name, type, pk").
		Where("pk > 0 OR name = 'parent_store_id'").Order("pk DESC").Find(&keys).Error
	if err != nil {
		return false, err
	}
	if len(keys) != 2 || keys[0].Name != "store_id" || keys[1].Name != "parent_store_id" || keys[1].PK != 0 ||
		!strings.EqualFold(keys[0].Type, "INTEGER") || !strings.EqualFold(keys[1].Type, "INTEGER") {
		return false, nil
	}
	var mismatch []int
	err = db.Table(table).Select("1").
		Where("store_id IS NOT parent_store_id OR typeof(parent_store_id) <> 'integer'").
		Limit(1).Find(&mismatch).Error
	return len(mismatch) == 0, err
}

// EachRoom joins store IDs inside their normalized semester. The same room
// metadata can occur for every lecture in a semester. Collapse only complete,
// byte-identical projections, retaining different observations for selection.
func (d *Database) EachRoom(ctx context.Context, visit func(int64, Row, Row, Row, Row) error) error {
	db := d.db.WithContext(ctx)
	const semester = "COALESCE(CAST(r.semester_id AS INTEGER), 0)"
	const childSemester = "COALESCE(CAST(semester_id AS INTEGER), 0)"
	query := db.Table(scheduleRooms + " AS r").Where("r.store_id IS NOT NULL")
	fields := []string{semester + " AS term"}
	names := []string{"id", "nameZh", "nameEn", "code"}
	parts := []struct {
		alias, table, parent string
		names                []string
	}{
		{"r", scheduleRooms, "", append(slices.Clone(names), "floor", "virtual", "seatsForLesson", "remark", "seats")},
		{"b", scheduleRooms + "_building", "r", names},
		{"c", scheduleRooms + "_building_campus", "b", names},
		{"t", scheduleRooms + "_roomType", "r", names},
	}
	for _, part := range parts {
		columns, err := d.Fields(ctx, part.table)
		if err != nil {
			return err
		}
		var selected []string
		for _, name := range part.names {
			if slices.Contains(columns, name) {
				selected = append(selected, name)
				fields = append(fields, part.alias+"."+name+" AS "+part.alias+"_"+name)
			}
		}
		if part.parent == "" {
			continue
		}
		aligned, err := alignedRoomChildren(db, part.table)
		if err != nil {
			return err
		}
		if aligned {
			query = query.Joins("LEFT JOIN " + part.table + " AS " + part.alias +
				" ON " + part.alias + ".store_id=" + part.parent + ".store_id" +
				" AND COALESCE(CAST(" + part.alias + ".semester_id AS INTEGER), 0)=" + semester)
			continue
		}
		// SQLite's single MIN aggregate selects the remaining columns from the
		// same row. This preserves the existing lowest-store-ID child rule.
		projection := "parent_store_id, " + childSemester + " AS term, MIN(store_id) AS store_id"
		if len(selected) > 0 {
			projection += ", " + strings.Join(selected, ", ")
		}
		first := db.Table(part.table).Select(projection).Group("parent_store_id, " + childSemester)
		query = query.Joins("LEFT JOIN (?) AS "+part.alias+" ON "+part.alias+".term="+semester+
			" AND "+part.alias+".parent_store_id="+part.parent+".store_id", first)
	}
	return eachQuery(ctx, query.Select("DISTINCT "+strings.Join(fields, ", ")), func(row Row) error {
		project := func(index int) Row {
			part := parts[index]
			values := make(Row, len(part.names))
			for _, name := range part.names {
				values[name] = row[part.alias+"_"+name]
			}
			return values
		}
		return visit(row["term"].(int64), project(0), project(1), project(2), project(3))
	})
}
