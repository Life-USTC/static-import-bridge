package importer

import (
	"context"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

// The first source row wins, even when its projected value is missing or invalid.
func firstChildValue[T any](ctx context.Context, source *snapshot.Database, table, field string, project func(any) *T) (map[int64]*T, error) {
	values := make(map[int64]*T)
	err := source.EachChildValue(ctx, table, field, func(key, value any) {
		parent, ok := integer(key)
		if !ok {
			return
		}
		if _, exists := values[parent]; !exists {
			values[parent] = project(value)
		}
	})
	return values, err
}

func firstRow(rows []snapshot.Row) snapshot.Row {
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// Multi-field joins follow the same first-child rule. Project the fields
// before the next scan overwrites the borrowed row.
func firstChildRow[T any](ctx context.Context, source *snapshot.Database, table string, project func(snapshot.Row) T) (map[int64]T, error) {
	values := make(map[int64]T)
	err := source.EachBorrowed(ctx, table, func(row snapshot.Row) error {
		parent, ok := integer(row["parent_store_id"])
		if !ok {
			return nil
		}
		if _, exists := values[parent]; !exists {
			values[parent] = project(row)
		}
		return nil
	})
	return values, err
}

// Preserve missing lists as nil and present lists with no valid entries as
// empty arrays. Keep source order and repeated values.
func groupedIntegers(ctx context.Context, source *snapshot.Database, table, field string) (map[int64][]int64, error) {
	groups := map[int64][]int64{}
	err := source.EachChildValue(ctx, table, field, func(key, value any) {
		parent, ok := integer(key)
		if !ok {
			return
		}
		if number, ok := integer(value); ok {
			groups[parent] = append(groups[parent], number)
		} else if groups[parent] == nil {
			groups[parent] = []int64{}
		}
	})
	return groups, err
}

func groupedRows(ctx context.Context, source *snapshot.Database, table string) (map[int64][]snapshot.Row, error) {
	rows := map[int64][]snapshot.Row{}
	err := source.Each(ctx, table, func(row snapshot.Row) error {
		if parent, ok := integer(row["parent_store_id"]); ok {
			rows[parent] = append(rows[parent], row)
		}
		return nil
	})
	return rows, err
}

// Keep the source order and duplicates for each parent. Only projected
// values survive the callback, so the scanner can reuse its row map.
func groupedChildren[T any](ctx context.Context, source *snapshot.Database, table string, project func(snapshot.Row) T) (map[int64][]T, error) {
	rows := make(map[int64][]T)
	err := source.EachBorrowed(ctx, table, func(row snapshot.Row) error {
		if parent, ok := integer(row["parent_store_id"]); ok {
			rows[parent] = append(rows[parent], project(row))
		}
		return nil
	})
	return rows, err
}

func groupedNames(ctx context.Context, source *snapshot.Database, table string) (map[int64][]string, error) {
	names := make(map[int64][]string)
	err := source.EachChildValue(ctx, table, "cn", func(key, value any) {
		if parent, ok := integer(key); ok {
			names[parent] = append(names[parent], text(value))
		}
	})
	return names, err
}
