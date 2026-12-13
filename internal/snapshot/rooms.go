package snapshot

import (
	"context"
	"slices"
	"strings"
)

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
