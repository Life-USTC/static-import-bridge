package importer

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

const highestJSInteger = 1<<53 - 1

// Positions and fetch IDs are keys in the published representation. Numeric
// strings and fractional values cannot substitute for SQLite integer IDs.
func youngPosition(value any) (int64, bool) {
	switch n := value.(type) {
	case int64:
		return n, n >= 0 && n <= highestJSInteger
	case float64:
		return int64(n), n >= 0 && n <= highestJSInteger && n == float64(int64(n))
	default:
		return 0, false
	}
}

type childTable struct {
	columns  []string
	byParent map[int64][]snapshot.Row
}

func readChildren(ctx context.Context, db *snapshot.Database, table string) (childTable, error) {
	columns, err := db.Fields(ctx, table)
	if err != nil {
		return childTable{}, err
	}
	result := childTable{columns: columns, byParent: make(map[int64][]snapshot.Row)}
	err = db.Each(ctx, table, func(row snapshot.Row) error {
		if id, ok := integer(row["parent_store_id"]); ok {
			result.byParent[id] = append(result.byParent[id], row)
		}
		return nil
	})
	return result, err
}

// Older publications store nested objects in child tables. Keep field order
// when reconstructing documents, and leave out SQLite bookkeeping columns.
func sourceDocument(row snapshot.Row, names []string) profileObject {
	fields := make(profileObject, 0, len(names))
	for _, name := range names {
		switch name {
		case "store_id", "fetch_id", "parent_store_id", "position", "value", "list_type":
			continue
		}
		fields = append(fields, pair{name, row[name]})
	}
	return fields
}

var activityArrayFields = []string{"organizer", "organizer_dictText", "sponsor", "sponsor_dictText"}

type activityChildren struct {
	lists     map[string][]string
	slots     []venue
	rawPlaces any
}

func activityDetails(ctx context.Context, db *snapshot.Database, table string) (map[int64]*activityChildren, error) {
	result := make(map[int64]*activityChildren)
	children := func(id int64) *activityChildren {
		if result[id] == nil {
			result[id] = &activityChildren{lists: make(map[string][]string)}
		}
		return result[id]
	}
	for _, key := range activityArrayFields {
		child := table + "_" + key
		exists, err := db.HasTable(ctx, child)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		values, err := readChildren(ctx, db, child)
		if err != nil {
			return nil, err
		}
		for id, items := range values.byParent {
			// A valid dense sequence is a permutation of [0, len). Place
			// items directly and reject a duplicate, a gap or a sparse tail.
			ordered, used := make([]string, len(items)), make([]bool, len(items))
			for _, item := range items {
				i, ok := youngPosition(item["position"])
				text, valid := item["value"].(string)
				if !ok || !valid || i >= int64(len(items)) || used[i] {
					return nil, fmt.Errorf("invalid Young source array %s", key)
				}
				ordered[i], used[i] = text, true
			}
			children(id).lists[key] = ordered
		}
	}
	dto := table + "_itemPlaceDTO"
	slots := dto + "_places"
	for _, child := range []string{dto, slots} {
		exists, err := db.HasTable(ctx, child)
		if err != nil || !exists {
			return result, err
		}
	}
	venues, err := readChildren(ctx, db, dto)
	if err != nil {
		return nil, err
	}
	times, err := readChildren(ctx, db, slots)
	if err != nil {
		return nil, err
	}
	position := func(row snapshot.Row) int64 { n, _ := integer(row["position"]); return n }
	for id, groups := range venues.byParent {
		var original []any
		mapped := []venue{}
		for _, group := range groups {
			store, ok := integer(group["store_id"])
			if !ok {
				continue
			}
			rows := times.byParent[store]
			slices.SortStableFunc(rows, func(a, b snapshot.Row) int { return cmp.Compare(position(a), position(b)) })
			observations := make([]any, 0, len(rows))
			for _, row := range rows {
				mapped = addVenue(mapped, row)
				observations = append(observations, sourceDocument(row, times.columns))
			}
			document := sourceDocument(group, venues.columns)
			document.set("places", observations)
			original = append(original, document)
		}
		if len(original) == 0 {
			continue
		}
		record := children(id)
		record.slots = mapped
		if len(original) == 1 {
			record.rawPlaces = original[0]
		} else {
			record.rawPlaces = original
		}
	}
	return result, nil
}

func (c activityChildren) mapRow(row snapshot.Row, columns []string, active bool, raw string) (activity, error) {
	for key := range c.lists {
		if row[key] != nil {
			return activity{}, errors.New("duplicate inline and child Young source values")
		}
	}
	if raw == "" {
		doc := sourceDocument(row, columns)
		for _, key := range activityArrayFields {
			if list, found := c.lists[key]; found {
				doc.set(key, list)
			}
		}
		if c.rawPlaces != nil {
			doc.set("itemPlaceDTO", c.rawPlaces)
		}
		var err error
		raw, err = encodeProfileJSON(doc)
		if err != nil {
			return activity{}, err
		}
	}
	return mapActivity(row, active, raw, c.slots, c.lists), nil
}
